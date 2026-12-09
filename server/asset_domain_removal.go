package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"antifox/db"
)

const maxDomainRemovalBody = 1 << 20

// domainRemovalJSON rejects ambiguous destructive requests: only one JSON object,
// known fields and unique top-level keys are accepted, within the body limit.
func domainRemovalJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDomainRemovalBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "请求体无效或超过 1 MB")
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		writeErr(w, http.StatusBadRequest, "请求体必须是 JSON 对象")
		return false
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err = decoder.Token()
		key, ok := token.(string)
		// encoding/json matches struct field names without case sensitivity.
		// Canonicalize here so mode/Mode cannot silently override each other.
		key = strings.ToLower(key)
		if err != nil || !ok || seen[key] {
			writeErr(w, http.StatusBadRequest, "JSON 字段无效或重复")
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			writeErr(w, http.StatusBadRequest, "无效 JSON: "+err.Error())
			return false
		}
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		writeErr(w, http.StatusBadRequest, "无效 JSON 对象")
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "只接受一个 JSON 对象")
		return false
	}
	decoder = json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		writeErr(w, http.StatusBadRequest, "无效 JSON 字段: "+err.Error())
		return false
	}
	return true
}

func domainRemovalError(w http.ResponseWriter, err error) {
	var invalid *db.RemovalValidationError
	switch {
	case errors.Is(err, db.ErrRemovalPreviewChanged):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.As(err, &invalid):
		writeErr(w, http.StatusBadRequest, invalid.Error())
	default:
		log.Printf("[assets-domain-removal] %v", err)
		writeErr(w, http.StatusInternalServerError, "处理资产移除失败")
	}
}

func (s *Server) previewAssetDomainRemoval(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req db.DomainRemovalRequest
	if !domainRemovalJSON(w, r, &req) {
		return
	}
	result, err := as.PreviewDomainRemoval(r.Context(), req)
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) removeAssetRootDomains(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req db.DomainRemovalRequest
	if !domainRemovalJSON(w, r, &req) {
		return
	}
	result, err := as.RemoveRootDomains(r.Context(), req, auditActor(r))
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	s.m.pg.RecordAudit(auditActor(r), "asset", "remove_root_domains", "success", clientIP(r),
		fmt.Sprintf("批量移除 %d 个根域及 %d 条关联资产", result.RootCount, result.Total),
		map[string]any{"space_id": as.SpaceID(), "domains": result.Domains, "counts": result.Counts,
			"total": result.Total, "ip_policy": result.IPPolicy, "exclude_future": result.ExcludeFuture,
			"reason": req.Reason, "exclusions_added": result.ExclusionsAdded, "ip_exclusions_added": result.IPExclusionsAdded})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) listRootDomainExclusions(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	items, err := as.ListAssetExclusions(r.Context())
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	if items == nil {
		items = []db.AssetExclusion{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) deleteRootDomainExclusions(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	var req struct {
		Kind   string   `json:"kind"`
		Values []string `json:"values"`
	}
	if !domainRemovalJSON(w, r, &req) {
		return
	}
	deleted, err := as.DeleteAssetExclusions(r.Context(), req.Kind, req.Values)
	if err != nil {
		domainRemovalError(w, err)
		return
	}
	s.m.pg.RecordAudit(auditActor(r), "asset", "delete_exclusions", "success", clientIP(r),
		fmt.Sprintf("解除 %d 条资产排除规则", deleted),
		map[string]any{"space_id": as.SpaceID(), "kind": req.Kind, "values": req.Values, "deleted": deleted})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}
