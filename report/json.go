package report

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"antifox/db"
)

// JSONSchemaVersion 随机器可读报告的结构变化递增。
// 下游（工单系统/CI/二次开发）靠它判断字段语义，不要在字段含义变更时忘了改。
const JSONSchemaVersion = "1.0"

// jsonEnvelope 是交付用的 JSON 报告外壳。
//
// 关键设计：正文直接内嵌同一个 reportDoc —— 与 Markdown 报告**同源同一次构建**。
// 若各自从数据库重新拼装，两份报告迟早会不一致（一条改了另一条没改），
// 而客户拿到手的两份文件互相矛盾是致命的。
type jsonEnvelope struct {
	SchemaVersion string         `json:"schema_version"`
	GeneratedAt   string         `json:"generated_at"`
	AssetCounts   map[string]int `json:"asset_counts,omitempty"`
	*reportDoc
}

// BuildJSON 生成机器可读报告（与 BuildMarkdown 同源）。
func BuildJSON(ctx context.Context, pg *db.DB, in *GenInput) ([]byte, error) {
	doc := BuildDoc(ctx, pg, in)
	env := jsonEnvelope{
		SchemaVersion: JSONSchemaVersion,
		GeneratedAt:   doc.Meta.Date,
		AssetCounts:   in.AssetCounts,
		reportDoc:     doc,
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 JSON 报告失败: %w", err)
	}
	return b, nil
}

// GenerateJSONFile 把 JSON 报告写到磁盘，返回路径。
func GenerateJSONFile(ctx context.Context, pg *db.DB, in *GenInput, workDir, taskID string) (string, error) {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", fmt.Errorf("创建报告目录失败: %w", err)
	}
	b, err := BuildJSON(ctx, pg, in)
	if err != nil {
		return "", err
	}
	p := filepath.Join(workDir, fmt.Sprintf("task-%s-%s.json", safeName(taskID), nowStamp(ctx)))
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return "", fmt.Errorf("写入 JSON 报告失败: %w", err)
	}
	return p, nil
}
