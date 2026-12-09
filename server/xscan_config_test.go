package server

import (
	"strings"
	"testing"
)

// 参数校验必须挡住越界值：并发设成 10000 会把出口打满，后果在扫描日志里看不出来
// （只表现为"什么都扫不到"），所以这一层不能只靠前端。
func TestValidateOverrideBounds(t *testing.T) {
	f, ok := xscanConfigFieldByKey("spider.concurrency")
	if !ok {
		t.Fatal("白名单里应有 spider.concurrency")
	}
	if _, err := validateOverride(f, float64(0)); err == nil {
		t.Fatal("并发 0 必须被拒（会让扫描空转）")
	}
	if _, err := validateOverride(f, float64(10000)); err == nil {
		t.Fatal("并发 10000 必须被拒（会把出口打满）")
	}
	if v, err := validateOverride(f, float64(80)); err != nil || v.(int) != 80 {
		t.Fatalf("合法值应通过: %v %v", v, err)
	}
	// 字符串形式也要认（前端表单可能传来字符串）
	if v, err := validateOverride(f, "30"); err != nil || v.(int) != 30 {
		t.Fatalf("字符串整数应接受: %v %v", v, err)
	}
	if _, err := validateOverride(f, "abc"); err == nil {
		t.Fatal("非整数必须被拒")
	}
	// 小数必须被拒：并发数没有 2.5 个
	if _, err := validateOverride(f, 2.5); err == nil {
		t.Fatal("小数必须被拒")
	}
}

func TestValidateOverrideBoolAndEnum(t *testing.T) {
	b, _ := xscanConfigFieldByKey("spider.similarity_page_dom.use")
	if v, err := validateOverride(b, false); err != nil || v.(bool) {
		t.Fatalf("bool 覆盖失败: %v %v", v, err)
	}
	if v, err := validateOverride(b, "true"); err != nil || !v.(bool) {
		t.Fatalf("字符串 bool 应接受: %v %v", v, err)
	}

	e, _ := xscanConfigFieldByKey("spider.crawler_priority")
	if v, err := validateOverride(e, "breadth-first"); err != nil || v.(string) != "breadth-first" {
		t.Fatalf("枚举合法值应通过: %v %v", v, err)
	}
	if _, err := validateOverride(e, "random-walk"); err == nil {
		t.Fatal("枚举非法值必须被拒")
	}
}

// 白名单里每一项的默认值都必须自身通过校验：
// 否则"恢复默认"会把一个非法值写进去，扫描直接起不来。
func TestConfigFieldDefaultsAreValid(t *testing.T) {
	for _, f := range xscanConfigFields {
		if f.Group == "" || f.Label == "" || f.Help == "" {
			t.Fatalf("%s 缺少分组/名称/说明（看板上会显示成空白）", f.Key)
		}
		if _, err := validateOverride(f, f.Default); err != nil {
			t.Fatalf("%s 的默认值 %v 不合法: %v", f.Key, f.Default, err)
		}
	}
}

// 白名单里不能有重复键：重复会让"当前值"到底取哪个变得不确定。
func TestConfigFieldKeysUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range xscanConfigFields {
		if seen[f.Key] {
			t.Fatalf("重复的参数键: %s", f.Key)
		}
		seen[f.Key] = true
		if strings.Count(f.Key, ".") > 2 {
			t.Fatalf("%s 层级过深，apply_overrides 只支持到三层", f.Key)
		}
	}
}

// --chunk 是包装器参数，绝不能写进 xscan 的 config.yaml（那里没有这个键）。
// 混为一谈的结果是"看板上改了 chunk，实际扫描毫无变化"——最难查的一类问题。
func TestChunkIsWrapperArgNotYAML(t *testing.T) {
	f, ok := xscanConfigFieldByKey("chunk")
	if !ok {
		t.Fatal("白名单里应有 chunk")
	}
	if !f.Wrapper {
		t.Fatal("chunk 必须标记为 Wrapper（否则会被当成 yaml 键去 patch 配置）")
	}
	if f.Default.(int) != 1 {
		t.Fatalf("chunk 默认应为 1（每扫完一个站点就回写进度），实际 %v", f.Default)
	}
	// 边界：0 会让 for 循环步长为 0 直接死循环/崩溃，必须挡住
	if _, err := validateOverride(f, 0); err == nil {
		t.Fatal("chunk=0 必须被拒")
	}
	if _, err := validateOverride(f, 51); err == nil {
		t.Fatal("chunk=51 超出上限必须被拒")
	}
}

// 注入给 config.yaml 的覆盖值里不能出现 wrapper 参数。
func TestOverridesForScan_excludesWrapperArgs(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	srv := &Server{m: m}
	mgr := newXScanManager(srv)

	prev, hadPrev, _ := m.pg.GetSetting(xscanConfigKey)
	t.Cleanup(func() {
		if hadPrev {
			_ = m.pg.SetSetting(xscanConfigKey, prev)
		} else {
			_ = m.pg.SetSetting(xscanConfigKey, "")
		}
	})
	_ = m.pg.SetSetting(xscanConfigKey, `{"chunk":3,"spider.max_depth":5}`)

	yamlOv := mgr.overridesForScan()
	if _, bad := yamlOv["chunk"]; bad {
		t.Fatalf("chunk 不该出现在 yaml 覆盖里: %v", yamlOv)
	}
	if yamlOv["spider.max_depth"] == nil {
		t.Fatalf("yaml 类参数应保留: %v", yamlOv)
	}
	if got := mgr.wrapperChunk(); got != 3 {
		t.Fatalf("wrapperChunk 应读到 3，实际 %d", got)
	}
}
