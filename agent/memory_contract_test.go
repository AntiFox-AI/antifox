package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"antifox/db"
)

func TestGraphOverviewExposesFailureAndPrimitiveSummary(t *testing.T) {
	// 静态合同测试：检查 JSON 字段名与 planner/worker 规则一致，避免数据已写入但 overview 不注入。
	s := string(workerSystem("", "/w")) + plannerSystem("goal", "/w")
	for _, want := range []string{"record_attempt", "recent_failures", "attempts_by_outcome", "primitives", "observed_facts", "inferred_facts", "intents_by_phase"} {
		if !strings.Contains(s, want) {
			t.Fatalf("worker/planner 固定提示应教会读取 %q", want)
		}
	}
	// primitive schema 保持可 JSON 编码的标准字段。
	b, err := json.Marshal(db.Primitive{NodeID: 1, Type: "credential", Host: "api.example.com"})
	if err != nil || !json.Valid(b) {
		t.Fatalf("primitive DTO JSON invalid: %s err=%v", b, err)
	}
}
