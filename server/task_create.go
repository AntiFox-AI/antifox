package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"antifox/db"
)

type taskRequestError struct{ message string }

func (e *taskRequestError) Error() string { return e.message }

func taskCreationHTTPStatus(err error) int {
	var invalid *taskRequestError
	if errors.As(err, &invalid) {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// createTaskFromRequest shares validation and task creation between the HTTP API
// and subscriptions. It intentionally does not start an engine: subscription
// callers must first persist the asset association and its task claim.
func (s *Server) createTaskFromRequest(spaceID int64, req createTaskReq) (*Task, error) {
	if spaceID <= 0 {
		return nil, &taskRequestError{message: "请先创建并进入研究空间"}
	}
	if strings.TrimSpace(req.Description) == "" {
		req.Description = "未命名任务"
	}
	if req.LLMProfileID != nil {
		if _, ok := s.loadProfileConfig(*req.LLMProfileID); !ok {
			return nil, &taskRequestError{message: "所选 LLM 配置不存在或未设置 API Key"}
		}
	}
	if req.TimeoutSeconds < 0 {
		req.TimeoutSeconds = 0
	}
	if s.m == nil || s.m.pg == nil {
		return nil, fmt.Errorf("task database unavailable")
	}
	return s.m.CreateTaskInSpace(spaceID, strings.TrimSpace(req.Name), req.Description,
		req.Goal, strings.TrimSpace(req.Egress), req.LLMProfileID, req.TimeoutSeconds)
}

// startCreatedTask preserves the normal task pipeline: goals are seeded before
// the event-driven planner starts, so it cannot observe a half-created task.
func (s *Server) startCreatedTask(t *Task) {
	go func() {
		s.engine.emitActivity(t, db.Activity{Worker: "planner", Kind: "round", Summary: "第 0 轮目标拆解"})
		goals := s.createGoals(s.ctx, t, func(r db.Activity) {
			s.engine.emitActivity(t, r)
		})
		for _, g := range goals {
			summary := g.Text
			if g.VulnClass != "" {
				summary = fmt.Sprintf("[%s] %s", g.VulnClass, g.Text)
			}
			s.engine.emitActivity(t, db.Activity{Worker: "planner", Kind: "text", Summary: summary})
		}
		s.engine.Run(s.ctx, t)
	}()
}
