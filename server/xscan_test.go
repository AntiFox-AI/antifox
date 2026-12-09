package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// newXScanTestEnv 建一个带可控 dataDir 的 Server，便于放假的扫描脚本。
func newXScanTestEnv(t *testing.T) (*Manager, *Server, string) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td)
	t.Cleanup(func() {
		// 收尾：停掉可能还在跑的扫描，避免 goroutine 泄漏到其他测试。
		for _, j := range s.xscan.jobs {
			if j.cancel != nil {
				j.cancel()
			}
		}
	})
	return m, s, td
}

// writeFakeScanner 写入假扫描脚本：输出两行后按需 sleep/退出。
func writeFakeScanner(t *testing.T, dataDir string, body string) {
	t.Helper()
	dir := filepath.Join(dataDir, "xss", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "xss_scan.py"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func postXScan(t *testing.T, h http.HandlerFunc, spaceID int64, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(http.MethodPost, "/api/xscan/start", nil)
	} else {
		r = httptest.NewRequest(http.MethodPost, "/api/xscan/start", strings.NewReader(body))
	}
	r.Header.Set("X-Space-ID", strconv.FormatInt(spaceID, 10))
	rec := httptest.NewRecorder()
	h(rec, r)
	return rec
}

// 扫描模块的核心契约：由看板触发、直接跑工具进程、输出被收进日志、终态可查询。
// 全程不涉及任何 LLM 调用——这条测试就是那个"不经过大模型"的守门人。
func TestXScanRunsToolAndCapturesLog(t *testing.T) {
	_, s, dataDir := newXScanTestEnv(t)
	writeFakeScanner(t, dataDir, `import sys
print("开始扫描 space", sys.argv[-1])
print("扫完 2 个 host")
`)

	rec := postXScan(t, s.xscanStart, 42, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", rec.Code, rec.Body.String())
	}

	var job xscanJob
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		job = s.xscan.snapshot(42)
		if job.State == xscanStateFinished || job.State == xscanStateError {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if job.State != xscanStateFinished {
		t.Fatalf("扫描终态 = %q (err=%q logs=%v)，期望 finished", job.State, job.Err, job.Logs)
	}
	if len(job.Logs) == 0 {
		t.Fatal("扫描输出没有收进日志，看板将无法显示进度")
	}
	joined := strings.Join(job.Logs, "\n")
	if !strings.Contains(joined, "扫完 2 个 host") {
		t.Fatalf("日志缺少扫描器输出：%v", job.Logs)
	}
}

// 同一空间不允许并发扫描：两个 xscan 会抢同一个出口和同一批 host，把进度写乱。
func TestXScanRejectsConcurrentRunPerSpace(t *testing.T) {
	_, s, dataDir := newXScanTestEnv(t)
	writeFakeScanner(t, dataDir, `import time
print("long scan")
time.sleep(3)
`)

	if rec := postXScan(t, s.xscanStart, 43, ""); rec.Code != http.StatusOK {
		t.Fatalf("首次启动失败：%d %s", rec.Code, rec.Body.String())
	}
	rec := postXScan(t, s.xscanStart, 43, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("并发启动应 409，实际 %d body=%s", rec.Code, rec.Body.String())
	}
}

// 停止必须让作业进入 stopped 且不再被后续进程退出码覆盖成 error。
func TestXScanStopMarksStopped(t *testing.T) {
	_, s, dataDir := newXScanTestEnv(t)
	writeFakeScanner(t, dataDir, `import time
print("running")
time.sleep(30)
`)

	if rec := postXScan(t, s.xscanStart, 44, ""); rec.Code != http.StatusOK {
		t.Fatalf("启动失败：%d %s", rec.Code, rec.Body.String())
	}
	// 等它真的跑起来
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !s.xscan.Running(44) {
		time.Sleep(20 * time.Millisecond)
	}

	job, err := s.xscan.Stop(44)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if job.State != xscanStateStopped {
		t.Fatalf("停止后状态 = %q，期望 stopped", job.State)
	}
	// 停第二次要报错，而不是伪装成功
	if _, err := s.xscan.Stop(44); err == nil {
		t.Fatal("重复停止应返回错误")
	}
}

// 缺空间 id 必须拒绝：扫描按空间隔离，没有空间就无从谈起。
func TestXScanRequiresSpace(t *testing.T) {
	_, s, dataDir := newXScanTestEnv(t)
	writeFakeScanner(t, dataDir, `print("x")`)

	rec := postXScan(t, s.xscanStart, 0, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 space 应 400，实际 %d", rec.Code)
	}
}

// 扫描器没装时要给出可理解的原因，而不是空转。
func TestXScanStartFailsWhenScriptMissing(t *testing.T) {
	_, s, _ := newXScanTestEnv(t) // 不写脚本
	rec := postXScan(t, s.xscanStart, 45, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("缺脚本应 409，实际 %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if msg, _ := body["error"].(string); !strings.Contains(msg, "扫描器未安装") {
		t.Fatalf("错误信息应说明扫描器未安装，得到 %q", msg)
	}
}
