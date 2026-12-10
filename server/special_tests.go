package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"antifox/db"
)

// SpecialTestManager 管理专项测试的收集/检测作业（独立于任务引擎）。
type SpecialTestManager struct {
	srv         *Server
	mu          sync.Mutex
	collectJobs map[int64]*specialCollectJob
	scanJobs    map[int64]*specialScanJob
	// 上次验证成功的 LLM profile：粘住它，避免每条资产都先撞不可用网关。
	prefProfile int64
}

func newSpecialTestManager(s *Server) *SpecialTestManager {
	return &SpecialTestManager{srv: s, collectJobs: map[int64]*specialCollectJob{}, scanJobs: map[int64]*specialScanJob{}}
}

// specialTestDir 返回专项工作目录 <data>/special-tests/<id>/。
func (s *Server) specialTestDir(id int64) string {
	return filepath.Join(s.dataDir, "special-tests", strconv.FormatInt(id, 10))
}

func (s *Server) specialPG(w http.ResponseWriter) *db.DB {
	if s.m == nil || s.m.pg == nil {
		writeErr(w, 503, "数据库不可用")
		return nil
	}
	return s.m.pg
}

func specialTestPathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// ---------- CRUD ----------

func (s *Server) listSpecialTests(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	items, total, err := pg.ListSpecialTests(q, limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}

func (s *Server) createSpecialTest(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	var in db.SpecialTest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	in.ID = 0
	t, err := pg.CreateSpecialTest(&in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, t)
}

func (s *Server) getSpecialTest(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	counts, _ := pg.SpecialAssetCounts(id)
	candCounts, _ := pg.SpecialCandidateCounts(id)
	runs, _, _ := pg.ListSpecialRuns(id, 10, 0)
	writeJSON(w, 200, map[string]any{
		"test":             t,
		"asset_counts":     counts,
		"candidate_counts": candCounts,
		"runs":             runs,
	})
}

func (s *Server) updateSpecialTest(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	existing, err := pg.GetSpecialTest(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if existing == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	var in db.SpecialTest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	in.ID = id
	// 脚本路径/哈希不由前端覆盖，保留服务端登记值。
	in.POCScriptPath = existing.POCScriptPath
	in.POCScriptSHA256 = existing.POCScriptSHA256
	if strings.TrimSpace(in.POCScriptName) == "" {
		in.POCScriptName = existing.POCScriptName
	}
	t, err := pg.UpdateSpecialTest(&in)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, t)
}

func (s *Server) deleteSpecialTest(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	// 先停作业，避免删除后仍有进程写库。
	s.special.StopCollect(id)
	s.special.StopScan(id)
	if err := pg.DeleteSpecialTest(id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeErr(w, 404, "专项不存在")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	_ = os.RemoveAll(s.specialTestDir(id))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) specialTestPlugins(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, assetSubscriptionPlugins())
}

// ---------- 资产 ----------

func (s *Server) importSpecialAssets(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	var in struct {
		Text   string `json:"text"`
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "upload"
	}
	existing, err := pg.ExistingSpecialAssetKeys(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	lines := strings.FieldsFunc(in.Text, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == ';' || r == '\t' || r == ' '
	})
	inserted, duplicates, invalid := 0, 0, 0
	invalidSamples := []string{}
	seen := map[string]bool{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		host, port, rawURL := normalizeSpecialHost(line)
		if host == "" || !validSpecialHost(host) {
			invalid++
			if len(invalidSamples) < 20 {
				invalidSamples = append(invalidSamples, line)
			}
			continue
		}
		key := specialAssetKey(host, port)
		if existing[key] || seen[key] {
			duplicates++
			continue
		}
		seen[key] = true
		root := specialRootDomain(host)
		_, ierr := pg.InsertSpecialAsset(id, &db.SpecialTestAsset{
			AssetKey: key, Host: host, Port: port, RootDomain: root, Source: source, URL: rawURL,
		}, true)
		if ierr != nil {
			invalid++
			continue
		}
		inserted++
	}
	if inserted > 0 && t.Status == "draft" {
		_ = pg.SetSpecialTestStatus(id, "ready")
	}
	writeJSON(w, 200, map[string]any{
		"inserted": inserted, "duplicates": duplicates, "invalid": invalid,
		"invalid_samples": invalidSamples,
	})
}

func (s *Server) listSpecialAssets(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	if status == "all" {
		status = ""
	}
	limit := atoiDefault(q.Get("limit"), 50)
	offset := atoiDefault(q.Get("offset"), 0)
	items, total, err := pg.ListSpecialAssets(id, status, strings.TrimSpace(q.Get("q")), limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	counts, _ := pg.SpecialAssetCounts(id)
	writeJSON(w, 200, map[string]any{"items": items, "total": total, "counts": counts})
}

func (s *Server) deleteSpecialAssets(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	var in struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	n, err := pg.DeleteSpecialAssets(id, in.IDs)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

// ---------- POC ----------

func (s *Server) getSpecialPOC(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	scriptText := ""
	if t.POCScriptPath != "" {
		if b, err := os.ReadFile(t.POCScriptPath); err == nil {
			scriptText = string(b)
		}
	}
	writeJSON(w, 200, map[string]any{
		"poc_kind":          t.POCKind,
		"poc_config":        t.POCConfig,
		"poc_script_name":   t.POCScriptName,
		"poc_script_text":   scriptText,
		"poc_script_sha256": t.POCScriptSHA256,
	})
}

func (s *Server) saveSpecialPOC(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeErr(w, 403, "权限不足：仅管理员可配置 POC 脚本")
		return
	}
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	var in struct {
		POCKind       string         `json:"poc_kind"`
		POCConfig     map[string]any `json:"poc_config"`
		POCScriptName string         `json:"poc_script_name"`
		POCScriptText string         `json:"poc_script_text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if in.POCKind != "" {
		t.POCKind = in.POCKind
	}
	if in.POCConfig != nil {
		t.POCConfig = in.POCConfig
	}
	if strings.TrimSpace(in.POCScriptText) != "" {
		name := strings.TrimSpace(in.POCScriptName)
		if name == "" {
			name = "poc.py"
		}
		path, sha, werr := s.writeSpecialPOCScript(id, name, in.POCScriptText)
		if werr != nil {
			writeErr(w, 500, werr.Error())
			return
		}
		t.POCScriptName = name
		t.POCScriptPath = path
		t.POCScriptSHA256 = sha
	}
	saved, err := pg.UpdateSpecialTest(t)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, saved)
}

func (s *Server) uploadSpecialPOC(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeErr(w, 403, "权限不足：仅管理员可上传 POC 脚本")
		return
	}
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		writeErr(w, 400, "解析上传失败: "+err.Error())
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少 file 字段")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 512<<10))
	if err != nil {
		writeErr(w, 400, "读取文件失败")
		return
	}
	name := "poc.py"
	if hdr != nil && strings.TrimSpace(hdr.Filename) != "" {
		name = filepath.Base(hdr.Filename)
	}
	path, sha, werr := s.writeSpecialPOCScript(id, name, string(data))
	if werr != nil {
		writeErr(w, 500, werr.Error())
		return
	}
	t.POCScriptName = name
	t.POCScriptPath = path
	t.POCScriptSHA256 = sha
	if t.POCKind == "" {
		t.POCKind = "python"
	}
	saved, err := pg.UpdateSpecialTest(t)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"test": saved, "sha256": sha, "size": len(data)})
}

func (s *Server) writeSpecialPOCScript(testID int64, name, text string) (path, sha string, err error) {
	dir := filepath.Join(s.specialTestDir(testID), "poc")
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == "/" {
		name = "poc.py"
	}
	path = filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256([]byte(text))
	return path, hex.EncodeToString(sum[:]), nil
}

func (s *Server) testSpecialPOC(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeErr(w, 403, "权限不足：仅管理员可执行 POC 脚本")
		return
	}
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	var in struct {
		Target string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	target := strings.TrimSpace(in.Target)
	if target == "" {
		writeErr(w, 400, "缺少 target")
		return
	}
	host, port, rawURL := normalizeSpecialHost(target)
	if host == "" {
		writeErr(w, 400, "target 无法解析")
		return
	}
	if rawURL != "" {
		target = rawURL
	} else if port > 0 {
		target = fmt.Sprintf("https://%s:%d", host, port)
	} else {
		target = "https://" + host
	}
	asset := &db.SpecialTestAsset{ID: 0, TestID: id, AssetKey: specialAssetKey(host, port), Host: host, Port: port, RootDomain: specialRootDomain(host), URL: target}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(effectiveTimeout(t))*time.Millisecond)
	defer cancel()
	res := s.executeSpecialPOC(ctx, t, asset, target)
	status := "clean"
	switch {
	case res.Err != "" && res.NetworkError:
		status = "unreachable"
	case res.Err != "":
		status = "error"
	case res.Hit:
		status = "hit"
	case res.Inconclusive:
		status = "inconclusive"
	}
	writeJSON(w, 200, map[string]any{
		"status": status, "hit": res.Hit, "inconclusive": res.Inconclusive,
		"network_error": res.NetworkError, "title": res.Title, "evidence": res.Evidence,
		"detail": res.Detail, "exit_code": res.ExitCode, "stdout": res.Stdout,
		"stderr": res.Stderr, "duration_ms": res.DurationMS, "err": res.Err,
	})
}

// ---------- 模型 ----------

func (s *Server) getSpecialModels(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	t, err := pg.GetSpecialTest(id)
	if err != nil || t == nil {
		writeErr(w, 404, "专项不存在")
		return
	}
	rows, err := pg.Query(`SELECT id, name, model, format FROM llm_profiles WHERE api_key <> '' ORDER BY id DESC`)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	defer rows.Close()
	models := []map[string]any{}
	for rows.Next() {
		var pid int64
		var name, model, format string
		if err := rows.Scan(&pid, &name, &model, &format); err != nil {
			continue
		}
		models = append(models, map[string]any{"id": pid, "name": name, "model": model, "format": format})
	}
	writeJSON(w, 200, map[string]any{"models": models, "selected_profile_id": t.ModelProfileID})
}

func (s *Server) setSpecialModel(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	var in struct {
		ProfileID int64 `json:"profile_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if err := pg.SetSpecialTestModel(id, in.ProfileID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "selected_profile_id": in.ProfileID})
}

// ---------- 状态 / 结果 / 运行 ----------

func (s *Server) specialTestStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	writeJSON(w, 200, map[string]any{
		"collect": s.special.collectSnapshot(id),
		"scan":    s.special.scanSnapshot(id),
	})
}

func (s *Server) listSpecialResults(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	q := r.URL.Query()
	status := strings.TrimSpace(q.Get("status"))
	if status == "all" {
		status = ""
	}
	limit := atoiDefault(q.Get("limit"), 50)
	offset := atoiDefault(q.Get("offset"), 0)
	items, total, err := pg.ListSpecialAssets(id, status, strings.TrimSpace(q.Get("q")), limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	counts, _ := pg.SpecialAssetCounts(id)
	writeJSON(w, 200, map[string]any{"items": items, "total": total, "counts": counts})
}

func (s *Server) listSpecialRuns(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 20)
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	items, total, err := pg.ListSpecialRuns(id, limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total})
}
