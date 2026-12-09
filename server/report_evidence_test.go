package server

import (
	"testing"

	"antifox/db"
)

func TestFilterReportFindingNodesEvidenceGate(t *testing.T) {
	nodes := []*db.Node{
		{ID: 1, Kind: db.KindFinding},
		{ID: 2, Kind: db.KindFinding},
		{ID: 3, Kind: db.KindFinding},
	}
	levels := map[int64]string{
		1: db.EvidenceMachineVerified,
		2: db.EvidenceTextOnly,
		// id 3 故意缺失：旧 finding 未回填时默认保守处理
	}

	got := filterReportFindingNodes(nodes, levels, false, nil)
	if len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("默认报告必须只含 machine_verified，got %v", reportNodeIDs(got))
	}

	// 显式 include_unverified 放出 text_only + legacy 空等级，但 id filter 仍生效。
	got = filterReportFindingNodes(nodes, levels, true, map[int64]bool{2: true, 3: true})
	if len(got) != 2 || got[0].ID != 2 || got[1].ID != 3 {
		t.Fatalf("include_unverified + finding_ids 过滤错误，got %v", reportNodeIDs(got))
	}

	// 显式选中一个 text_only finding 也不能绕开默认验证门槛。
	got = filterReportFindingNodes(nodes, levels, false, map[int64]bool{2: true})
	if len(got) != 0 {
		t.Fatalf("text_only 不应进入默认报告，got %v", reportNodeIDs(got))
	}
}

func reportNodeIDs(nodes []*db.Node) []int64 {
	out := make([]int64, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n.ID)
	}
	return out
}
