package server

import (
	"antifox/db"
	"antifox/enrich"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (s *Server) registerSpaceRoutes(mux *http.ServeMux) {
	// 跨空间数据看板：'研究空间'之上的总览页消费，汇总所有空间指标。
	mux.HandleFunc("GET /api/overview/global", s.globalOverview)
	// 全空间任务批量控制：总览页的"全部暂停/全部继续"。
	// 这是跨空间写操作，越权风险高于单任务 control，RBAC 里单独要求 task:write。
	mux.HandleFunc("POST /api/overview/tasks/control", s.controlAllTasks)
	mux.HandleFunc("GET /api/spaces", s.listSpaces)
	// 空间卡片统计（资产/漏洞/token/运行态）。必须注册在 /api/spaces/{space} 之前可读性更好，
	// 但 Go 1.22 的 mux 按"更具体的模式优先"匹配，字面量 stats 会胜过通配 {space}，无需额外处理。
	mux.HandleFunc("GET /api/spaces/stats", s.spacesStats)
	mux.HandleFunc("POST /api/spaces", s.createSpace)
	mux.HandleFunc("GET /api/spaces/{space}", s.getSpace)
	mux.HandleFunc("PUT /api/spaces/{space}", s.editSpace)
	mux.HandleFunc("DELETE /api/spaces/{space}", s.deleteSpace)
	mux.HandleFunc("GET /api/spaces/{space}/overview", s.spaceOverview)
	mux.HandleFunc("GET /api/spaces/{space}/records", s.listSpaceRecords)
	mux.HandleFunc("POST /api/spaces/{space}/records", s.createSpaceRecord)
	mux.HandleFunc("GET /api/spaces/{space}/records/{record}", s.getSpaceRecord)
	mux.HandleFunc("PUT /api/spaces/{space}/records/{record}", s.editSpaceRecord)
	mux.HandleFunc("DELETE /api/spaces/{space}/records/{record}", s.deleteSpaceRecord)
	mux.HandleFunc("GET /api/spaces/{space}/records/{record}/file", s.spaceRecordFile)
	mux.HandleFunc("GET /api/spaces/{space}/records/{record}/history", s.spaceRecordHistory)
	mux.HandleFunc("GET /api/spaces/{space}/relations", s.listSpaceRelations)
	mux.HandleFunc("POST /api/spaces/{space}/relations", s.createSpaceRelation)
	mux.HandleFunc("PUT /api/spaces/{space}/relations/{relation}", s.editSpaceRelation)
	mux.HandleFunc("DELETE /api/spaces/{space}/relations/{relation}", s.deleteSpaceRelation)
}
func spaceAPIError(w http.ResponseWriter, err error) {
	code := 500
	if errors.Is(err, db.ErrRevisionConflict) {
		code = 409
	} else if errors.Is(err, db.ErrSpaceMismatch) {
		code = 400
	} else {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			switch pg.Code {
			case "23505":
				code = 409
			case "23503", "23514", "22P02":
				code = 400
			}
		} else {
			code = 400
		}
	}
	writeErr(w, code, err.Error())
}
func researchJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(out); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return false
	}
	return true
}
func pathRecord(w http.ResponseWriter, r *http.Request, key string) (int64, bool) {
	id, e := strconv.ParseInt(r.PathValue(key), 10, 64)
	if e != nil || id <= 0 {
		writeErr(w, 400, "invalid "+key+" id")
		return 0, false
	}
	return id, true
}
func (s *Server) listSpaces(w http.ResponseWriter, r *http.Request) {
	out, e := s.m.pg.ListSpaces()
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) createSpace(w http.ResponseWriter, r *http.Request) {
	var in db.Space
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.CreateSpace(in.Name, in.Goal, in.Description)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 201, out)
}
func (s *Server) getSpace(w http.ResponseWriter, r *http.Request) {
	out, e := s.m.pg.GetSpace(requestSpaceID(r))
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if out == nil {
		writeErr(w, 404, "space not found")
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) editSpace(w http.ResponseWriter, r *http.Request) {
	var in db.Space
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.UpdateSpace(requestSpaceID(r), in.Name, in.Goal, in.Description)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if out == nil {
		writeErr(w, 404, "space not found")
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) spaceOverview(w http.ResponseWriter, r *http.Request) {
	out, e := s.m.pg.SpaceOverview(requestSpaceID(r))
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) listSpaceRecords(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, e := s.m.pg.ListRecords(requestSpaceID(r), db.RecordFilter{Kind: q.Get("kind"), Status: q.Get("status"), Epistemic: q.Get("epistemic"), Search: q.Get("q"), Limit: atoiDefault(q.Get("limit"), 50), Offset: atoiDefault(q.Get("offset"), 0), IncludeLegacy: q.Get("include_legacy") == "1" || q.Get("include_legacy") == "true"})
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) createSpaceRecord(w http.ResponseWriter, r *http.Request) {
	var in db.ResearchRecord
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.CreateRecord(requestSpaceID(r), &in)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 201, out)
}
func (s *Server) getSpaceRecord(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "record")
	if !ok {
		return
	}
	out, e := s.m.pg.GetRecord(requestSpaceID(r), id)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if out == nil {
		writeErr(w, 404, "record not found")
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) editSpaceRecord(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "record")
	if !ok {
		return
	}
	var in db.ResearchRecord
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.UpdateRecord(requestSpaceID(r), id, &in)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if out == nil {
		writeErr(w, 404, "record not found")
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) deleteSpaceRecord(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "record")
	if !ok {
		return
	}
	if existing, e := s.m.pg.GetRecord(requestSpaceID(r), id); e != nil {
		spaceAPIError(w, e)
		return
	} else if existing == nil {
		writeErr(w, 404, "record not found")
		return
	}
	if e := s.m.pg.DeleteRecord(requestSpaceID(r), id); e != nil {
		spaceAPIError(w, e)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) spaceRecordHistory(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "record")
	if !ok {
		return
	}
	if existing, e := s.m.pg.GetRecord(requestSpaceID(r), id); e != nil {
		spaceAPIError(w, e)
		return
	} else if existing == nil {
		writeErr(w, 404, "record not found")
		return
	}
	rows, e := s.m.pg.Query(`SELECT h.snapshot FROM research_record_revisions h JOIN research_records r ON r.id=h.record_id WHERE r.space_id=$1 AND r.id=$2 ORDER BY h.revision DESC LIMIT 200`, requestSpaceID(r), id)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var b json.RawMessage
		if e = rows.Scan(&b); e != nil {
			spaceAPIError(w, e)
			return
		}
		out = append(out, b)
	}
	if e = rows.Err(); e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) listSpaceRelations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, e := s.m.pg.ListRelations(requestSpaceID(r), q.Get("status"), atoiDefault(q.Get("limit"), 50), atoiDefault(q.Get("offset"), 0), q.Get("include_legacy") == "1" || q.Get("include_legacy") == "true")
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) createSpaceRelation(w http.ResponseWriter, r *http.Request) {
	var in db.Relation
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.CreateRelation(requestSpaceID(r), &in)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	writeJSON(w, 201, out)
}
func (s *Server) editSpaceRelation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "relation")
	if !ok {
		return
	}
	var in db.Relation
	if !researchJSON(w, r, &in) {
		return
	}
	out, e := s.m.pg.UpdateRelation(requestSpaceID(r), id, &in)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if out == nil {
		writeErr(w, 404, "relation not found")
		return
	}
	writeJSON(w, 200, out)
}
func (s *Server) deleteSpaceRelation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "relation")
	if !ok {
		return
	}
	if existing, e := s.m.pg.GetRelation(requestSpaceID(r), id); e != nil {
		spaceAPIError(w, e)
		return
	} else if existing == nil {
		writeErr(w, 404, "relation not found")
		return
	}
	if e := s.m.pg.DeleteRelation(requestSpaceID(r), id); e != nil {
		spaceAPIError(w, e)
		return
	}
	w.WriteHeader(204)
}

// removeSpaceFile validates canonical containment before deleting generated data.
func (s *Server) removeSpaceFile(path string) error {
	root, e := filepath.Abs(s.dataDir)
	if e != nil {
		return e
	}
	root, e = filepath.EvalSymlinks(root)
	if e != nil {
		return e
	}
	target, e := filepath.Abs(path)
	if e != nil {
		return e
	}
	target, e = filepath.EvalSymlinks(target)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	rel, e := filepath.Rel(root, target)
	if e != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("generated file outside data directory: %s", path)
	}
	return os.RemoveAll(target)
}
func (s *Server) deleteSpace(w http.ResponseWriter, r *http.Request) {
	sid := requestSpaceID(r)
	if worker, ok := s.m.enrichSpaces.LoadAndDelete(sid); ok {
		worker.(*enrich.Engine).Close()
	}
	tasks := s.tasksInSpace(sid)
	s.reportMu.Lock()
	generating := false
	for _, t := range tasks {
		if job := s.reportJobs[t.ID]; job != nil && job.Status == "generating" {
			generating = true
		}
	}
	s.reportMu.Unlock()
	if generating {
		writeErr(w, 409, "空间内仍有报告生成任务，请完成后再删除")
		return
	}
	for _, t := range tasks {
		s.engine.Pause(t.ID)
	}
	// Cancel conversational work and remove pending triggers before deleting owners.
	convs, e := s.m.pg.ForSpace(sid).ListConversations()
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	s.chatMu.Lock()
	for _, t := range tasks {
		if c := s.chatCancel[t.ID]; c != nil {
			c()
		}
	}
	for _, c := range convs {
		if cancel := s.chatCancel[s.convBusyKey(c.ID)]; cancel != nil {
			cancel()
		}
	}
	s.chatMu.Unlock()
	s.queueMu.Lock()
	for key, q := range s.triggerQ {
		kept := q[:0]
		for _, item := range q {
			if item.spaceID != sid {
				kept = append(kept, item)
			}
		}
		s.triggerQ[key] = kept
	}
	s.queueMu.Unlock()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		busy := false
		for _, t := range tasks {
			if s.engine.inflightCount(t.ID) > 0 {
				busy = true
			}
		}
		if !busy {
			break
		}
		select {
		case <-deadline.C:
			writeErr(w, 409, "空间任务正在停止，请稍后重试删除")
			return
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
	// Collect evidence directories while ownership is still present.
	rows, e := s.m.pg.Query(`SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE e.space_id=$1 UNION SELECT source_node_id FROM research_records WHERE space_id=$1 AND source_node_id IS NOT NULL`, sid)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	paths := []string{}
	for rows.Next() {
		var id int64
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			spaceAPIError(w, e)
			return
		}
		paths = append(paths, s.evidenceDir(id))
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		spaceAPIError(w, e)
		return
	}

	// Transcripts use globally unique numeric exploration/conversation session IDs.
	// Select only owned prefixes; never enumerate or remove unrelated user paths.
	sessions := map[string]bool{}
	for _, t := range tasks {
		sessions[fmt.Sprintf("exp%d-", t.ExpID)] = true
	}
	erows, err := s.m.pg.Query(`SELECT DISTINCT source_exploration_id::text FROM research_records WHERE space_id=$1 AND source_exploration_id IS NOT NULL`, sid)
	if err != nil {
		spaceAPIError(w, err)
		return
	}
	for erows.Next() {
		var value string
		if err = erows.Scan(&value); err != nil {
			erows.Close()
			spaceAPIError(w, err)
			return
		}
		if n, e := strconv.ParseInt(value, 10, 64); e == nil && n > 0 {
			sessions[fmt.Sprintf("exp%d-", n)] = true
		}
	}
	err = erows.Err()
	erows.Close()
	if err != nil {
		spaceAPIError(w, err)
		return
	}
	for _, conv := range convs {
		sessions[fmt.Sprintf("conv-%d", conv.ID)] = true
	}
	entries, err := os.ReadDir(filepath.Join(s.m.dir, "transcripts"))
	if err != nil && !os.IsNotExist(err) {
		spaceAPIError(w, err)
		return
	}
	for _, entry := range entries {
		for prefix := range sessions {
			if strings.HasSuffix(prefix, "-") && strings.HasPrefix(entry.Name(), prefix) || entry.Name() == prefix || entry.Name() == prefix+".jsonl" {
				paths = append(paths, filepath.Join(s.m.dir, "transcripts", entry.Name()))
				break
			}
		}
	}
	if s.m.traffic != nil && sid > 1 {
		if e := s.m.traffic.CloseSpace(sid); e != nil {
			spaceAPIError(w, e)
			return
		}
	}
	result, e := s.m.pg.DeleteSpace(sid)
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	if result == nil {
		writeErr(w, 404, "space not found")
		return
	}
	s.m.mu.Lock()
	for _, t := range tasks {
		delete(s.m.tasks, t.ID)
		if s.m.active == t.ID {
			s.m.active = ""
		}
	}
	s.m.mu.Unlock()
	for _, t := range tasks {
		s.engine.removeTask(t.ID)
	}
	paths = append(paths, filepath.Join(s.m.dir, "spaces", strconv.FormatInt(sid, 10)))
	if sid > 1 {
		paths = append(paths, filepath.Join(s.m.dir, "traffic", "_spaces", "space-"+strconv.FormatInt(sid, 10)))
	}
	failed := []string{}
	if s.m.traffic != nil && sid == 1 {
		if err := s.m.traffic.CloseSpace(1); err != nil {
			failed = append(failed, err.Error())
		}
	}
	for _, p := range append(paths, result.Files...) {
		if e := s.removeSpaceFile(p); e != nil {
			failed = append(failed, e.Error())
		}
	}
	writeJSON(w, 200, map[string]any{"deleted": sid, "deleted_tasks": len(result.TaskIDs), "file_cleanup_errors": failed})
}

// spaceRecordFile serves captured screenshot evidence independently of task lifetime.
func (s *Server) spaceRecordFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathRecord(w, r, "record")
	if !ok {
		return
	}
	rec, err := s.m.pg.GetRecord(requestSpaceID(r), id)
	if err != nil {
		spaceAPIError(w, err)
		return
	}
	if rec == nil || rec.Kind != "evidence" || rec.SourceNodeID == nil {
		writeErr(w, 404, "evidence not found")
		return
	}
	var metadata struct {
		Filename string `json:"filename"`
	}
	if json.Unmarshal(rec.Context, &metadata) != nil || metadata.Filename == "" || filepath.Base(metadata.Filename) != metadata.Filename {
		writeErr(w, 404, "evidence file not found")
		return
	}
	base := s.evidenceDir(*rec.SourceNodeID)
	target, err := filepath.EvalSymlinks(filepath.Join(base, metadata.Filename))
	if err != nil {
		writeErr(w, 404, "evidence file not found")
		return
	}
	absoluteBase, err := filepath.Abs(base)
	if err != nil {
		writeErr(w, 404, "evidence file not found")
		return
	}
	rel, err := filepath.Rel(absoluteBase, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		writeErr(w, 404, "evidence file not found")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, target)
}

// globalOverview 返回跨空间聚合看板数据（不绑定单个空间，无需 X-Space-ID）。
func (s *Server) globalOverview(w http.ResponseWriter, r *http.Request) {
	out, e := s.m.pg.GlobalOverview()
	if e != nil {
		spaceAPIError(w, e)
		return
	}
	// 运行中任务数必须用**与任务列表同一套派生逻辑**重算。
	// 数据库里的 status 只会是 created/终态：任务在跑时 DB 仍是 created（running 是
	// 内存态派生值）。直接用 DB 计数会把 created 一律算成"运行中"，
	// 于是从没启动过、或因 LLM 不可用而空转的任务也被算作运行中——总览数字于是不可信。
	live := map[int64]struct{ running, tasks int }{}
	for _, t := range s.m.List() {
		if t.SpaceID <= 0 {
			continue
		}
		c := live[t.SpaceID]
		c.tasks++
		if s.deriveTaskStatus(t) == "running" {
			c.running++
		}
		live[t.SpaceID] = c
	}
	totalRunning := 0
	for i := range out.Spaces {
		if c, ok := live[out.Spaces[i].ID]; ok {
			out.Spaces[i].Tasks = c.tasks
			out.Spaces[i].Running = c.running
		} else {
			// 内存里没有该空间的任务 → 确实没有活任务
			out.Spaces[i].Running = 0
		}
		totalRunning += out.Spaces[i].Running
	}
	out.Totals.RunningTask = totalRunning
	writeJSON(w, 200, out)
}

// controlAllTasks 对**所有空间**的未终态任务执行统一的暂停/继续。
//
// 为什么需要：总览是跨空间视角，用户在总览上看到"多个空间都在烧 token"时，
// 需要一键止损或一键恢复，而不是逐个空间点进去暂停。
//
// 语义边界：
//   - 只处理未终态任务（done/failed/timeout 不碰）——终态任务的"继续"属于 rerun，
//     会重置状态并重新烧钱，不能用"继续"这个按钮顺手触发。
//   - 与单任务 control 走同一套 Engine/Persist 调用，保证右侧状态派生逻辑一致。
func (s *Server) controlAllTasks(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		// SpaceID 可选：0/缺省 = 全部空间（首页"全部暂停/继续"的默认语义）；
		// 指定空间时只动该空间的任务——供后续"只停某个空间"与测试隔离使用。
		SpaceID int64 `json:"space_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "pause" && action != "resume" {
		writeErr(w, 400, "action must be pause|resume")
		return
	}

	var changed, skipped int
	ids := make([]string, 0, 16)
	for _, t := range s.m.List() {
		if t == nil || t.SpaceID <= 0 {
			continue
		}
		if req.SpaceID > 0 && t.SpaceID != req.SpaceID {
			continue
		}
		if isTerminalStatus(t.Status) {
			skipped++
			continue
		}
		if action == "pause" {
			s.engine.Pause(t.ID)
			t.Paused = true
		} else {
			s.engine.Run(s.ctx, t) // ensure loops are alive, then un-pause + nudge
			s.engine.Resume(t)
			t.Paused = false
		}
		if err := s.m.SetTaskPaused(t.ID, t.Paused); err != nil {
			log.Printf("[control-all] persist paused %s: %v", t.ID, err)
		}
		ids = append(ids, t.ID)
		changed++
	}

	log.Printf("[control-all] %s(space=%d)：影响 %d 个任务，跳过终态 %d 个", action, req.SpaceID, changed, skipped)
	out := map[string]any{
		"action":  action,
		"changed": changed,
		"skipped": skipped,
		"ids":     ids,
	}
	writeJSON(w, 200, out)
}
