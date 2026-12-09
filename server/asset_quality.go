package server

import (
	"net/http"
	"strconv"
	"strings"

	"antifox/db"
)

// GET /api/assets/filtered — 入库质量闸门的拒收台账。
// 让"挡掉了什么"可查：按原因汇总 + 明细（默认按命中次数排序），只读。
func (s *Server) listFilteredAssets(w http.ResponseWriter, r *http.Request) {
	as := s.assetStore(r)
	if as == nil {
		writeErr(w, http.StatusServiceUnavailable, "数据库不可用")
		return
	}
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	counts, err := as.FilteredCounts(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	items, err := as.ListFiltered(r.Context(), reason, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"counts": counts,
		"items":  items,
		"labels": map[string]string{
			db.FilterPlaceholder: "占位/保留域名（localhost、.invalid、占位店铺）",
			db.FilterRandomToken: "通配区随机标签主机",
			db.FilterWildcardZon: "已证实整区通配的父域下的假主机",
			db.FilterEmptyShell:  "边缘默认 403/404/409 空壳服务",
		},
	})
}
