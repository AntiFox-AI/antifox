package main

// 资产派生字段刷新 CLI（dry-run 默认开启）。
// 用法：go run ./cmd/refresh-assets [-apply]
import (
	"encoding/json"
	"fmt"
	"os"

	"antifox/db"
)

func main() {
	dsn := os.Getenv("ANTIFOX_PG_DSN")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "需要 ANTIFOX_PG_DSN")
		os.Exit(2)
	}
	apply := false
	for _, a := range os.Args[1:] {
		if a == "-apply" {
			apply = true
		}
	}
	d, err := db.Open(dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "连接失败:", err)
		os.Exit(1)
	}
	defer d.Close()

	spaces, err := d.ListSpaces()
	if err != nil {
		fmt.Fprintln(os.Stderr, "读空间失败:", err)
		os.Exit(1)
	}
	var total db.AssetRefreshReport
	total.ByField = map[string]int{}
	for _, sp := range spaces {
		as := d.ForSpace(sp.ID).AssetsForSpace(sp.ID)
		rep, err := as.RefreshAssetDerivedFields(!apply)
		if err != nil {
			fmt.Fprintf(os.Stderr, "空间 %d 失败: %v\n", sp.ID, err)
			continue
		}
		if rep.Scanned == 0 {
			continue
		}
		fmt.Printf("空间 %-4d 检查 %-6d 需改 %-6d 跳过 %-4d  %v\n",
			sp.ID, rep.Scanned, rep.Changed, rep.Skipped, rep.ByField)
		if len(rep.Samples) > 0 && !apply {
			b, _ := json.MarshalIndent(rep.Samples[:min(3, len(rep.Samples))], "", "  ")
			fmt.Println(string(b))
		}
		for k, v := range rep.ByField {
			total.ByField[k] += v
		}
		total.Scanned += rep.Scanned
		total.Changed += rep.Changed
		total.Skipped += rep.Skipped
	}
	mode := "DRY-RUN（未写库）"
	if apply {
		mode = "已写库"
	}
	fmt.Printf("\n=== 合计 %s：检查 %d，需改 %d，跳过 %d ===\n", mode, total.Scanned, total.Changed, total.Skipped)
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
