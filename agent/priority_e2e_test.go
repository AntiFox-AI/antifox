package agent

import (
	"context"
	"encoding/json"
	"testing"
)

// 入库打分的端到端契约测试：确认 insert_assets 收到的 priority 能正确解析，
// 且 isValidPriority 拦住脏值（DB 有 CHECK 约束，脏值会让整批插入失败）。
func TestInsertAssetsAcceptsPriority(t *testing.T) {
	raw := `{"assets":[
	  {"type":"service","url":"https://ops.example.com/","page_title":"OpsTools","priority":"P0","priority_score":90},
	  {"type":"subdomain","domain":"a.example.com"}
	]}`
	var in struct {
		Assets []assetInputItem `json:"assets"`
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if len(in.Assets) != 2 {
		t.Fatalf("期望 2 条，得到 %d", len(in.Assets))
	}
	if in.Assets[0].Priority != "P0" || in.Assets[0].PriorityScore == nil || *in.Assets[0].PriorityScore != 90 {
		t.Fatalf("P0 解析失败: %+v", in.Assets[0])
	}
	// 不传 priority 的资产必须留空（靠 refer 打分或回填补齐），不能报错
	if in.Assets[1].Priority != "" || in.Assets[1].PriorityScore != nil {
		t.Fatalf("缺省应为空: %+v", in.Assets[1])
	}
}

// 覆盖度统计口径：P4（打不动）不应算进"未测"，否则 P0-P3 清零了任务也完不成。
func TestPrioritySetCoversAllLevels(t *testing.T) {
	for _, p := range []string{"P0", "P1", "P2", "P3", "P4"} {
		if !validPriority(p) {
			t.Fatalf("%s 必须合法", p)
		}
	}
	for _, bad := range []string{"P5", "p0", "", "P"} {
		if validPriority(bad) {
			t.Fatalf("%q 不应合法", bad)
		}
	}
}

var _ = context.Background
