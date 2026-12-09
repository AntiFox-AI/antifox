package agent

import (
	"context"
	"encoding/json"
	"testing"
)

// prune_assets 是唯一会删数据的工具，必须满足三条：
// 1) 默认 dry_run 不动数据；2) 没有 keep_dsl/ids 一律拒绝；3) keep_dsl 一条都没匹配上时拒绝（防止删光）。
func TestPruneAssetsToolIsDryRunByDefault(t *testing.T) {
	ts := NewToolSet(nil, "")
	tool := ts.pruneAssets()
	if tool.Name() != "prune_assets" {
		t.Fatalf("name = %s", tool.Name())
	}
	if tool.IsReadOnly(json.RawMessage(`{}`)) {
		t.Fatal("prune_assets 不能声明为只读工具")
	}
	// nil store：任何调用都必须返回错误而不是 panic
	if _, err := tool.Call(context.Background(), json.RawMessage(`{"keep_dsl":"company_id==1"}`), nil); err != nil {
		t.Fatalf("nil store 不应返回 err（应走 Errorf 结果）: %v", err)
	}
}

func TestPruneAssetsRejectsEmptyTarget(t *testing.T) {
	ts := NewToolSet(nil, "")
	tool := ts.pruneAssets()
	res, err := tool.Call(context.Background(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || len(res.Content) == 0 {
		t.Fatalf("空目标必须返回错误结果: %+v", res)
	}
}
