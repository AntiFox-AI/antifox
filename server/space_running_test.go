package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 空间总览的「运行中任务数」必须和任务列表同一口径：
// 终态任务不算运行中，引擎循环空转也不算。历史上这里用的是"引擎循环存在即
// running"，导致信息收集任务已经 done、空间卡片仍显示运行中。
func TestGlobalOverviewDoesNotCountFinishedTaskAsRunning(t *testing.T) {
	m, s, tok, spaceID := newOverviewTestEnv(t)

	task, err := m.CreateTaskInSpace(spaceID, "collect", "collect", "collect goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetTaskStatus(task.ID, "done"); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/overview/global", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.globalOverview(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Spaces []struct {
			ID      int64 `json:"id"`
			Running int   `json:"running"`
		} `json:"spaces"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, sp := range out.Spaces {
		if sp.ID == spaceID && sp.Running != 0 {
			t.Fatalf("空间 %d 的运行中任务数 = %d，终态任务不应计入", spaceID, sp.Running)
		}
	}
}
