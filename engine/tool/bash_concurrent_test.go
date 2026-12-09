package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"antifox/engine/permission"
)

// 一条命令能否与其他工具并行，取决于它是否可能产生副作用。
//
// 判错的代价不对称：把只读命令判成独占，只是白白串行（省 token 但不省时间）；
// 把写命令判成可并行，会出现两个命令同时改同一份文件/同一份数据——这种竞态
// 极难复现和排查。所以这里全是「保守」断言。
func TestBashConcurrent(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]any
		want bool
	}{
		// —— 只读侦察命令：应可并行 ——
		{"curl 探测", map[string]any{"command": "curl -s -o /dev/null -w '%{http_code}' https://x.com"}, false}, // -o 落盘 → 独占
		{"curl 直接输出", map[string]any{"command": "curl -s https://x.com/api | head -c 500"}, true},
		{"dig 解析", map[string]any{"command": "dig +short a.example.com"}, true},
		{"whois", map[string]any{"command": "whois example.com"}, true},
		{"cat 读文件", map[string]any{"command": "cat /tmp/urls.txt | wc -l"}, true},
		{"grep 搜索", map[string]any{"command": "grep -o 'api/[a-z]*' app.js | sort -u"}, true},
		{"错误重定向到 null 仍算只读", map[string]any{"command": "curl -s -m 5 https://x.com 2>/dev/null"}, true},

		// —— 写操作：必须独占 ——
		{"输出重定向写文件", map[string]any{"command": "curl -s https://x.com > out.txt"}, false},
		{"追加重定向", map[string]any{"command": "echo hi >> out.txt"}, false},
		{"rm 删除", map[string]any{"command": "rm -rf /tmp/x"}, false},
		{"mkdir 建目录", map[string]any{"command": "mkdir -p /tmp/a/b"}, false},
		{"sed -i 改文件", map[string]any{"command": "sed -i 's/a/b/' f.txt"}, false},
		{"跑 python 脚本", map[string]any{"command": "python3 analyze.py"}, false},
		{"跑 shell 脚本", map[string]any{"command": "bash run.sh"}, false},
		{"git 提交", map[string]any{"command": "git commit -am x"}, false},
		{"pip 安装", map[string]any{"command": "pip install requests"}, false},
		{"go build", map[string]any{"command": "go build -o x ./cmd"}, false},
		{"curl 落盘", map[string]any{"command": "curl -O https://x.com/a.zip"}, false},
		{"后台任务", map[string]any{"command": "curl -s https://x.com", "run_in_background": true}, false},
		{"起反弹监听", map[string]any{"command": "nc -lvnp 4444"}, false},
		{"空命令", map[string]any{"command": "  "}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, _ := json.Marshal(c.in)
			if got := bashConcurrent(raw); got != c.want {
				t.Fatalf("bashConcurrent(%v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// 非法输入必须按不可并发处理（fail-closed），不能因为解析失败就放行并行。
func TestBashConcurrentFailClosed(t *testing.T) {
	if bashConcurrent(json.RawMessage(`not json`)) {
		t.Fatal("非法 JSON 应判为不可并发")
	}
	if bashConcurrent(nil) {
		t.Fatal("nil 输入应判为不可并发")
	}
}

// Bash 工具必须真的把判据接到 Spec 上，否则并行永远不会发生。
func TestBashToolDeclaresConcurrency(t *testing.T) {
	b := NewBash()
	readOnly, _ := json.Marshal(map[string]any{"command": "dig +short example.com"})
	if !b.IsConcurrencySafe(readOnly) {
		t.Fatal("只读命令应被判定为可并发")
	}
	write, _ := json.Marshal(map[string]any{"command": "rm -rf /tmp/x"})
	if b.IsConcurrencySafe(write) {
		t.Fatal("写操作不应被判定为可并发")
	}
}

// RunCommand 供自定义 command 工具使用：即便 tc.Tasks 非空，也不能在 120s 或任何时点
// 被自动转后台，并且必须真按传入的 timeout 超时（不被 Bash 的 600s 上限截断）。
func TestRunCommandDoesNotAutoBackground(t *testing.T) {
	mgr, err := NewManager("test-run-cmd-" + t.Name())
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.KillAll()

	tc := &ToolContext{WorkingDir: t.TempDir(), Tasks: mgr}
	res, err := RunCommand(t.Context(), tc, "echo sync_ok", 5*time.Second)
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "sync_ok") {
		t.Fatalf("期望拿到同步输出 sync_ok，实际: %+v", res)
	}
	if strings.Contains(res.Content[0].Text, "moved to background") {
		t.Fatalf("RunCommand 不应转入后台: %s", res.Content[0].Text)
	}

	// 超时应报错退出，而不是转后台
	res2, err := RunCommand(t.Context(), tc, "sleep 2", 150*time.Millisecond)
	if err != nil {
		t.Fatalf("RunCommand timeout err: %v", err)
	}
	if !res2.IsError || !strings.Contains(res2.Content[0].Text, "timed out") {
		t.Fatalf("超时应报错，实际: %+v", res2)
	}

	// 危险命令仍受安全底线拦截
	res3, err := RunCommand(t.Context(), tc, "rm -rf /", time.Second)
	if err != nil {
		t.Fatalf("RunCommand safety floor err: %v", err)
	}
	if !res3.IsError {
		t.Fatal("破坏性命令应被安全底线拦截")
	}
}

// 直接访问平台数据库必须被硬拦：它会绕过空间隔离读到别的空间的数据
// （实测事故：空间 6 用 psql 无 space_id 条件读到全库 12,176 条资产，
// 把空间 3 的腾讯目标当成自己的目标扫了）。
func TestDBAccessBashBlocked(t *testing.T) {
	blocked := []string{
		`export PGPASSWORD=antifox_dev_pw; psql -h 127.0.0.1 -U antifox -d antifox -c "select 1"`,
		`psql -c "select * from assets"`,
		`pg_dump antifox > /tmp/a.sql`,
		`pg_restore -d antifox /tmp/a.sql`,
		`PGPASSWORD=x psql -h 127.0.0.1 -U antifox`,
		`psql postgresql://antifox:pw@127.0.0.1/antifox -c "select 1"`,
	}
	for _, c := range blocked {
		if !isDBAccessBash(c) {
			t.Fatalf("应拦截数据库直连: %s", c)
		}
	}
	allowed := []string{
		`curl -s https://target/api`,
		`dig +short example.com`,
		`cat /etc/hosts`,
		`grep -r "psql" ./README.md`, // 仅提到词，不是执行
		`echo "use list_assets instead of psql"`,
	}
	for _, c := range allowed {
		if isDBAccessBash(c) {
			t.Fatalf("不应拦截: %s", c)
		}
	}

	// 权限层必须真的返回 Denied（Bypass 模式下 AskUser 会被放行，只有 Denied 能拦住）
	d := NewBash().CheckPermissions(context.Background(),
		json.RawMessage(`{"command":"psql -c \"select * from assets\""}`), permission.Context{})
	if d.Behavior != permission.Deny {
		t.Fatalf("psql 命令必须被 Deny，实际 behavior=%v", d.Behavior)
	}
}
