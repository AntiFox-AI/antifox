package traffic

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSpaceProxyIsolation(t *testing.T) {
	root, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	legacy, err := root.ForSpace(1)
	if err != nil || legacy != root {
		t.Fatalf("space 1 compatibility: %v", err)
	}
	left, err := root.ForSpace(2)
	if err != nil {
		t.Fatal(err)
	}
	right, err := root.ForSpace(3)
	if err != nil {
		t.Fatal(err)
	}
	if left.ProxyAddr() == right.ProxyAddr() || left.CACertPath() == right.CACertPath() || left.db == right.db {
		t.Fatal("spaces share proxy, CA or database")
	}
	if left.dir != filepath.Join(root.dir, "_spaces", "space-2") {
		t.Fatalf("unexpected directory: %s", left.dir)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "response-"+r.Header.Get("X-Space-Probe")) })
	plain := httptest.NewServer(handler)
	defer plain.Close()
	secure := httptest.NewTLSServer(handler)
	defer secure.Close()
	for _, pair := range []struct {
		tr     *Traffic
		marker string
	}{{left, "left-only"}, {right, "right-only"}} {
		rawCA, err := os.ReadFile(pair.tr.CACertPath())
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(rawCA) {
			t.Fatal("invalid proxy CA")
		}
		proxyURL, _ := url.Parse(pair.tr.ProxyAddr())
		transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}, DisableKeepAlives: true}
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		for _, target := range []string{strings.Replace(plain.URL, "127.0.0.1", "localhost", 1), strings.Replace(secure.URL, "127.0.0.1", "localhost", 1)} {
			req, _ := http.NewRequest("POST", target+"/same-path", strings.NewReader(pair.marker))
			req.Header.Set("X-Space-Probe", pair.marker)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("space %d via %s: %v", pair.tr.SpaceID(), target, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "response-"+pair.marker {
				t.Fatalf("unexpected body %q", body)
			}
		}
		transport.CloseIdleConnections()
	}
	for _, pair := range []struct {
		tr             *Traffic
		marker, absent string
	}{{left, "left-only", "right-only"}, {right, "right-only", "left-only"}} {
		rows, total, err := pair.tr.Page("", "", "", TrafficFilter{}, 0, 20)
		if err != nil || total != 2 || len(rows) != 2 {
			t.Fatalf("space %d: rows=%d total=%d err=%v", pair.tr.SpaceID(), len(rows), total, err)
		}
		for _, row := range rows {
			req, resp, err := pair.tr.Get(row.ID)
			if err != nil || !strings.Contains(req, pair.marker) || !strings.Contains(resp, pair.marker) || strings.Contains(req+resp, pair.absent) {
				t.Fatalf("space %d leaked content: req=%q resp=%q err=%v", pair.tr.SpaceID(), req, resp, err)
			}
		}
		_, total, err = pair.tr.Page("", "", "", TrafficFilter{Body: pair.absent}, 0, 20)
		if err != nil || total != 0 {
			t.Fatalf("foreign body visible in space %d: %d %v", pair.tr.SpaceID(), total, err)
		}
		tools, err := root.ToolsForSpace(pair.tr.SpaceID())
		if err != nil {
			t.Fatal(err)
		}
		input, _ := json.Marshal(map[string]string{"id": rows[0].ID})
		result, err := tools[1].Call(context.Background(), input, nil)
		if err != nil || result.IsError || !strings.Contains(result.Flatten(), pair.marker) || strings.Contains(result.Flatten(), pair.absent) {
			t.Fatalf("scoped traffic_get: %s %v", result.Flatten(), err)
		}
	}
	_, count, err := root.Page("", "", "", TrafficFilter{}, 0, 20)
	if err != nil || count != 0 {
		t.Fatalf("legacy index includes child exchanges: %d %v", count, err)
	}
}

func TestSpaceCacheAndShutdown(t *testing.T) {
	dir := t.TempDir()
	root, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.SetUpstream("http://127.0.0.1:19090"); err != nil {
		t.Fatal(err)
	}
	const n = 10
	results := make(chan *Traffic, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); child, err := root.ForSpace(9); results <- child; errs <- err }()
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first *Traffic
	for child := range results {
		if first == nil {
			first = child
		}
		if child != first {
			t.Fatal("concurrent cache returned different instances")
		}
	}
	if first.Upstream() != root.Upstream() {
		t.Fatal("child did not inherit upstream")
	}
	if err := root.SetUpstream(""); err != nil {
		t.Fatal(err)
	}
	if first.Upstream() != "" {
		t.Fatal("upstream update not propagated")
	}
	insertExchange(t, first, "persist-1", "GET", "http://h/a", "space-nine", "persisted")
	addr, _ := url.Parse(first.ProxyAddr())
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal("second close", err)
	}
	if _, err := root.ForSpace(9); err == nil {
		t.Fatal("closed parent reopened child")
	}
	if _, _, err := first.Page("", "", "", TrafficFilter{}, 0, 10); err == nil {
		t.Fatal("child DB stayed open")
	}
	if conn, err := net.DialTimeout("tcp", addr.Host, 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("child listener stayed open")
	}
	reopened, err := Open(dir, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	again, err := reopened.ForSpace(9)
	if err != nil {
		t.Fatal(err)
	}
	_, total, err := again.Page("", "", "", TrafficFilter{}, 0, 10)
	if err != nil || total != 1 {
		t.Fatalf("space persistence: %d %v", total, err)
	}
	if _, err := reopened.ForSpace(0); err == nil {
		t.Fatal("missing space silently selected legacy")
	}
}

func TestSpaceCloseConnect(t *testing.T) {
	root, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	child, err := root.ForSpace(12)
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer target.Close()
	addr, _ := url.Parse(child.ProxyAddr())
	conn, err := net.DialTimeout("tcp", addr.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	targetURL, _ := url.Parse(target.URL)
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", targetURL.Host, targetURL.Host)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: "CONNECT"})
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("CONNECT response: %v %v", response, err)
	}
	if err := root.CloseSpace(12); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = reader.ReadByte(); err == nil {
		t.Fatal("CONNECT remained readable after close")
	}
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		t.Fatal("CONNECT remained open after close")
	}
	if conn, err := net.DialTimeout("tcp", addr.Host, 100*time.Millisecond); err == nil {
		conn.Close()
		t.Fatal("evicted proxy listener remained open")
	}
}

func TestDeleteLegacySpacePreservesChildren(t *testing.T) {
	root, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	child, err := root.ForSpace(7)
	if err != nil {
		t.Fatal(err)
	}
	insertExchange(t, root, "old", "GET", "http://h/a", "old-body", "old-response")
	insertExchange(t, child, "child", "GET", "http://h/a", "child-body", "child-response")
	for _, rel := range []string{"h/path", "_blobs/sha256", "_other"} {
		if err := os.MkdirAll(filepath.Join(root.dir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root.dir, rel, "keep-or-delete"), []byte(rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "retain")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root.dir, "h", "link")); err != nil {
		t.Fatal(err)
	}
	if err := root.CloseSpace(1); err != nil {
		t.Fatal(err)
	}
	if _, err := root.ForSpace(1); err == nil {
		t.Fatal("deleted legacy view returned")
	}
	if _, total, err := root.Page("", "", "", TrafficFilter{}, 0, 20); err != nil || total != 0 {
		t.Fatalf("legacy rows remain: %d %v", total, err)
	}
	var count int
	if err := root.db.QueryRow("SELECT COUNT(*) FROM bodies").Scan(&count); err != nil || count != 0 {
		t.Fatalf("legacy bodies remain: %d %v", count, err)
	}
	root.indexBody("late", "delayed-body", "delayed-response")
	if err := root.db.QueryRow("SELECT COUNT(*) FROM bodies").Scan(&count); err != nil || count != 0 {
		t.Fatal("late backfill restored deleted data")
	}
	for _, rel := range []string{"h", "_blobs"} {
		if _, err := os.Stat(filepath.Join(root.dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("legacy files remain: %s %v", rel, err)
		}
	}
	for _, rel := range []string{"_ca", "_index", "_spaces", "_other"} {
		if _, err := os.Stat(filepath.Join(root.dir, rel)); err != nil {
			t.Fatalf("reserved directory removed: %s %v", rel, err)
		}
	}
	if raw, err := os.ReadFile(outsideFile); err != nil || string(raw) != "outside" {
		t.Fatal("nested symlink followed", err)
	}
	if _, total, err := child.Page("", "", "", TrafficFilter{}, 0, 20); err != nil || total != 1 {
		t.Fatalf("child data removed: %d %v", total, err)
	}
	if _, err := root.ForSpace(8); err != nil {
		t.Fatal("root stopped creating children after legacy deletion", err)
	}
	if err := root.DeleteSpaceData(7); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(child.dir); !os.IsNotExist(err) {
		t.Fatalf("child directory remains: %v", err)
	}
}

func TestDeleteLegacyRejectsBlobSymlink(t *testing.T) {
	root, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	blobs := filepath.Join(root.dir, "_blobs")
	// Open created an empty blob directory inside this test's root.
	if filepath.Dir(blobs) != root.dir {
		t.Fatal("unexpected blobs target")
	}
	if err := os.Remove(blobs); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, blobs); err != nil {
		t.Fatal(err)
	}
	insertExchange(t, root, "retain", "GET", "http://h/a", "retain-body", "retain-response")
	if err := root.CloseSpace(1); err == nil {
		t.Fatal("symlink deletion target accepted")
	}
	if _, total, err := root.Page("", "", "", TrafficFilter{}, 0, 20); err != nil || total != 1 {
		t.Fatalf("invalid cleanup changed index: %d %v", total, err)
	}
}
