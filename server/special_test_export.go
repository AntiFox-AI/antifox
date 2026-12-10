package server

import (
	"archive/zip"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 专项测试：结果 Excel 导出 + 证据包下载。

func (s *Server) exportSpecialResults(w http.ResponseWriter, r *http.Request) {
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
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status == "all" {
		status = ""
	}
	assets, _, err := pg.ListSpecialAssets(id, status, "", 100000, 0)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sheet := xlsxSheet{
		Name: "专项结果",
		Columns: []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "Host", Width: 32},
			{Header: "端口", Num: true, Width: 8},
			{Header: "根域", Width: 24},
			{Header: "来源", Width: 16},
			{Header: "实际 URL", Width: 40},
			{Header: "状态", Width: 12},
			{Header: "判定", Width: 12},
			{Header: "依据", Width: 60},
			{Header: "尝试", Num: true, Width: 8},
			{Header: "测试时间", Width: 20},
		},
		Rows: make([][]any, 0, len(assets)),
	}
	for _, a := range assets {
		tested := ""
		if a.TestedAt != nil {
			tested = a.TestedAt.Format("2006-01-02 15:04:05")
		}
		sheet.Rows = append(sheet.Rows, []any{
			a.ID, a.Host, a.Port, a.RootDomain, a.Source, a.URL, a.Status,
			specialVerdictText(a.LLMVerdict), specialVerdictReason(a.LLMVerdict, a.ToolProbe),
			a.Attempts, tested,
		})
	}
	data, err := buildXLSX([]xlsxSheet{sheet})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	filename := fmt.Sprintf("special-test-%d-results.xlsx", id)
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func specialVerdictText(v map[string]any) string {
	if v == nil {
		return ""
	}
	if s, ok := v["verdict"].(string); ok {
		return s
	}
	return ""
}

func specialVerdictReason(verdict, probe map[string]any) string {
	if verdict != nil {
		if s, ok := verdict["reason"].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	if probe != nil {
		if s, ok := probe["evidence"].(string); ok {
			return s
		}
		if s, ok := probe["error"].(string); ok {
			return s
		}
	}
	return ""
}

func (s *Server) downloadSpecialEvidence(w http.ResponseWriter, r *http.Request) {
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
	root := filepath.Join(s.specialTestDir(id), "evidence")
	if _, err := os.Stat(root); err != nil {
		writeErr(w, 404, "该专项还没有证据文件")
		return
	}
	filename := fmt.Sprintf("special-test-%d-evidence.zip", id)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
	zw := zip.NewWriter(w)
	defer zw.Close()
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		header, zerr := zip.FileInfoHeader(info)
		if zerr != nil {
			return nil
		}
		header.Name = filepath.ToSlash(filepath.Join("evidence", rel))
		header.Method = zip.Deflate
		fw, zerr := zw.CreateHeader(header)
		if zerr != nil {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr == nil {
			_, _ = fw.Write(b)
		}
		return nil
	})
}
