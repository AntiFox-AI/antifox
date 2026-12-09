package server

import (
	"antifox/db"
	"antifox/traffic"
	"context"
	"net/http"
	"strconv"
	"strings"
)

type spaceContextKey struct{}

func requestSpaceID(r *http.Request) int64 {
	if id, ok := r.Context().Value(spaceContextKey{}).(int64); ok {
		return id
	}
	raw := r.Header.Get("X-Space-ID")
	if raw == "" {
		raw = r.URL.Query().Get("space_id")
	}
	id, _ := strconv.ParseInt(raw, 10, 64)
	return id
}
func (s *Server) spaceDB(r *http.Request) *db.DB { return s.m.pg.ForSpace(requestSpaceID(r)) }
func (s *Server) taskInSpace(r *http.Request, id string) (*Task, bool) {
	t, ok := s.m.Task(id)
	return t, ok && t.SpaceID == requestSpaceID(r)
}
func (s *Server) resolveTask(r *http.Request, id string) *Task {
	if id != "" && id != "active" {
		t, ok := s.taskInSpace(r, id)
		if ok {
			return t
		}
		return nil
	}
	if t := s.m.ActiveTask(); t != nil && t.SpaceID == requestSpaceID(r) {
		return t
	}
	for _, t := range s.m.List() {
		if t.SpaceID == requestSpaceID(r) {
			return t
		}
	}
	return nil
}

// literalSpaceSubroutes 是不表示空间 ID 的 /api/spaces/* 字面量子路由。
// 新增同类接口时必须在这里登记，否则会被中间件当成非法空间 ID 拒绝。
var literalSpaceSubroutes = map[string]bool{
	"stats": true,
}

func needsResearchSpace(path string) bool {
	for _, p := range []string{"/api/tasks", "/api/active", "/api/exploration", "/api/assets", "/api/companies", "/api/findings", "/api/conversations", "/api/chat", "/api/knowledge", "/api/traffic", "/api/reports", "/api/report/", "/api/report-assets/evidence", "/api/tokens", "/api/sync"} {
		if path == p || strings.HasPrefix(path, p+"/") || strings.HasSuffix(p, "/") && strings.HasPrefix(path, p) {
			return true
		}
	}
	if strings.HasPrefix(path, "/api/intercept/pending") || path == "/api/intercept/history" || strings.HasPrefix(path, "/api/intercept/task/") {
		return true
	}
	return path == "/api/stats" || path == "/api/report" || path == "/api/audit" || path == "/api/gc"
}

// withResearchSpace validates an immutable per-request scope before any handler.
// Platform configuration is shared; research data never falls back to a globally
// active task or legacy space when the browser has not selected a container.
func (s *Server) withResearchSpace(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := requestSpaceID(r)
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		isSpaces := len(parts) >= 2 && parts[0] == "api" && parts[1] == "spaces"
		if isSpaces && len(parts) > 2 {
			// 有些子路由是**字面量**而不是空间 ID（例如 /api/spaces/stats）。
			// 一律按 ID 解析会把它们挡成 400 "invalid space id"，接口等于不存在。
			if literalSpaceSubroutes[parts[2]] {
				isSpaces = false // 退回平台级作用域，不需要空间
			} else {
				pathID, err := strconv.ParseInt(parts[2], 10, 64)
				if err != nil || pathID <= 0 {
					writeErr(w, 400, "invalid space id")
					return
				}
				// Space management paths identify their scope explicitly; selecting a
				// different workspace does not prevent entering another from the index.
				id = pathID
			}
		}
		required := needsResearchSpace(r.URL.Path) || isSpaces && len(parts) > 2
		if required && id <= 0 {
			writeErr(w, 400, "请先创建并进入研究空间")
			return
		}
		if id > 0 {
			var exists bool
			if err := s.m.pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM research_spaces WHERE id=$1)`, id).Scan(&exists); err != nil {
				writeErr(w, 503, "space database unavailable")
				return
			} else if !exists {
				writeErr(w, 404, "space not found")
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), spaceContextKey{}, id))
		}
		if required {
			taskID := r.URL.Query().Get("task")
			if len(parts) > 2 && parts[1] == "tasks" {
				taskID = parts[2]
			}
			if len(parts) > 3 && parts[1] == "intercept" && parts[2] == "task" {
				taskID = parts[3]
			}
			if taskID != "" && taskID != "active" {
				if _, ok := s.taskInSpace(r, taskID); !ok {
					writeErr(w, 404, "task not found in this space")
					return
				}
			}
			if len(parts) > 2 && parts[1] == "findings" {
				nodeID, err := strconv.ParseInt(parts[2], 10, 64)
				if err != nil {
					writeErr(w, 400, "invalid finding id")
					return
				}
				var own bool
				err = s.m.pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE n.id=$1 AND e.space_id=$2)`, nodeID, id).Scan(&own)
				if err != nil || !own {
					writeErr(w, 404, "finding not found in this space")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) tasksInSpace(spaceID int64) []*Task {
	out := []*Task{}
	for _, t := range s.m.List() {
		if t.SpaceID == spaceID {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) requestTraffic(r *http.Request) *traffic.Traffic {
	if s.m.traffic == nil {
		return nil
	}
	tr, err := s.m.traffic.ForSpace(requestSpaceID(r))
	if err != nil {
		return nil
	}
	return tr
}
