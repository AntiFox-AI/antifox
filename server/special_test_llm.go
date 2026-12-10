package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"antifox/db"
	"antifox/report"
)

// 专项测试：大模型兜底裁决。
// 只做一件事：工具执行的证据不足以确定结论时，让模型基于「POC 说明 + 工具实测证据」裁决。
// 输出必须是白名单 JSON；非法输出一律当失败，绝不凭想象生成命中。

const specialTestVerifySystem = `你是漏洞验证裁决器。用户会给你一个漏洞/POC 说明，以及平台对某个目标实际执行 POC 得到的证据（退出码、stdout/stderr、HTTP 状态码、响应片段、匹配规则结果等）。
请只基于这些客观证据判断该目标是否存在该漏洞，不要凭空推测。

严格只输出一个 JSON 对象，不要输出 Markdown 代码块或多余文字：
{"verdict":"vuln|not_vuln|inconclusive","severity":"critical|high|medium|low|info|","reason":"简明依据","poc":"可复现的验证命令或请求（可选）"}

判定原则：
- 证据明确显示 PoC 命中（回显、特征页、报错、版本特征等）→ vuln；
- 证据明确显示不存在或已被防护 → not_vuln；
- 证据缺失、目标不可达、输出无法解读 → inconclusive。
宁可判 inconclusive 也不要误报。`

func (s *Server) judgeSpecialTest(ctx context.Context, m *SpecialTestManager, test *db.SpecialTest, asset *db.SpecialTestAsset, target string, probe map[string]any) (map[string]any, error) {
	facts, _ := json.MarshalIndent(map[string]any{
		"vuln_name":   test.VulnName,
		"description": test.Description,
		"poc_kind":    test.POCKind,
		"poc_config":  test.POCConfig,
		"target":      target,
		"asset_host":  asset.Host,
		"root_domain": asset.RootDomain,
		"tool_probe":  probe,
	}, "", "  ")
	user := "漏洞/POC 说明与工具实测证据：\n" + string(facts) + "\n\n请判定该目标是否存在该漏洞。"

	var profiles []*db.LLMProfile
	if test.ModelProfileID > 0 {
		if p, _ := s.m.pg.ProfileByID(test.ModelProfileID); p != nil {
			profiles = append(profiles, p)
		}
	}
	if len(profiles) == 0 {
		profiles = s.xscanVerifyProfiles()
	}
	if len(profiles) == 0 {
		return nil, fmt.Errorf("没有可用的 LLM 配置")
	}
	// 粘住上次成功的 profile：排在第一位，避免每条都先撞不可用网关。
	if m != nil && m.prefProfile > 0 {
		for i, p := range profiles {
			if p.ID == m.prefProfile && i > 0 {
				profiles = append([]*db.LLMProfile{p}, append(profiles[:i], profiles[i+1:]...)...)
				break
			}
		}
	}
	var lastErr error
	for _, prof := range profiles {
		v, err := s.judgeSpecialWithProfile(ctx, prof, user)
		if err != nil {
			lastErr = err
			continue
		}
		if m != nil {
			m.mu.Lock()
			m.prefProfile = prof.ID
			m.mu.Unlock()
		}
		v["model"] = prof.Model
		return v, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("所有模型均不可用")
	}
	return nil, lastErr
}

func (s *Server) judgeSpecialWithProfile(ctx context.Context, prof *db.LLMProfile, user string) (map[string]any, error) {
	out, err := report.CompleteWithProfile(ctx, prof, specialTestVerifySystem, user, 700)
	if err != nil {
		return nil, err
	}
	obj := extractJSONObject(out)
	if obj == nil {
		return nil, fmt.Errorf("模型输出不是合法 JSON")
	}
	verdict := strings.ToLower(strings.TrimSpace(fmt.Sprint(obj["verdict"])))
	switch verdict {
	case "vuln", "not_vuln", "inconclusive":
	default:
		return nil, fmt.Errorf("模型裁决非法: %q", verdict)
	}
	res := map[string]any{
		"verdict": verdict,
		"source":  "llm",
	}
	for _, k := range []string{"severity", "reason", "poc"} {
		if v, ok := obj[k]; ok {
			res[k] = v
		}
	}
	return res, nil
}
