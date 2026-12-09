package server

import (
	"fmt"
	"net/http"

	"antifox/db"
)

// 按质量规则清理存量垃圾。与「批量移除根域」同一套预览 + 令牌确认模型：
// 预览给出"按规则分组的条数与样本"，执行必须带回令牌；期间资产集合变化即 409。
func (s *Server) previewQualityCleanup(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req db.QualityCleanupRequest
	if !domainRemovalJSON(w, r, &req) {
		return
	}
	result, err := as.PreviewQualityCleanup(r.Context(), req)
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) cleanupQuality(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req db.QualityCleanupRequest
	if !domainRemovalJSON(w, r, &req) {
		return
	}
	result, err := as.CleanupQuality(r.Context(), req, auditActor(r))
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	s.m.pg.RecordAudit(auditActor(r), "asset", "cleanup_quality", "success", clientIP(r),
		fmt.Sprintf("按质量规则清理存量垃圾 %d 条（含孤儿镜像 %d 条）", result.Total, result.OrphanMirrors),
		map[string]any{"space_id": as.SpaceID(), "counts": result.Counts, "total": result.Total,
			"orphan_mirrors": result.OrphanMirrors})
	writeJSON(w, http.StatusOK, result)
}
