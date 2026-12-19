// Package traffic implements the request-recording subsystem (docs §10): an
// embedded go-mitmproxy proxy whose addon writes every target HTTP exchange into
// a human-browsable file tree, with a sidecar SQLite index for paged queries.
// Full capture, plaintext (no redaction), target HTTP only.
package traffic

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"antifox/db"
	"antifox/engine/permission"
	actool "antifox/engine/tool"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
	_ "modernc.org/sqlite"
)

const indexSchema = `
CREATE TABLE IF NOT EXISTS exchanges (
  id           TEXT PRIMARY KEY,
  ts           INTEGER,
  host         TEXT,
  method       TEXT,
  url_template TEXT,
  url          TEXT,
  status       INTEGER,
  content_type TEXT,
  req_len      INTEGER,
  resp_len     INTEGER,
  path         TEXT
);
CREATE INDEX IF NOT EXISTS idx_ex_host ON exchanges(host);
CREATE INDEX IF NOT EXISTS idx_ex_tmpl ON exchanges(host, url_template);
CREATE INDEX IF NOT EXISTS idx_ex_ts   ON exchanges(ts);
`

const maxInlineBody = 256 * 1024

// maxIndexBody caps how much of each decoded req/resp body goes into the full-text
// body index — enough for keyword search + snippets while bounding index growth on
// large HTML/asset responses.
const maxIndexBody = 64 * 1024

// bodyFTSSchema is the trigram FTS5 index over DECODED request/response bodies,
// powering "正文搜索" (human keyword search) AND step↔exchange correlation. It is a
// search aux keyed by exchange id (UNINDEXED, stored for retrieval); the exchanges
// table stays the source of truth, so any stale id here is harmless (it just won't
// join a real row). Created separately + guarded so a build lacking FTS5 degrades
// to metadata-only search instead of failing to open the store.
const bodyFTSSchema = `CREATE VIRTUAL TABLE IF NOT EXISTS bodies USING fts5(req, resp, id UNINDEXED, tokenize='trigram')`

// Traffic runs the recording proxy and owns the file tree + index.
type Traffic struct {
	dir   string
	addr  string
	db    *sql.DB
	wmu   sync.Mutex
	seq   atomic.Int64
	proxy *mproxy.Proxy
	// upstream is the global egress proxy every captured target request is forwarded
	// through (hide source IP / jump box). nil = dial targets directly. Hot-swappable
	// at runtime via SetUpstream, so the global-proxy toggle / per-task choice take
	// effect without restarting the MITM.
	upstream atomic.Pointer[url.URL]
	ftsOK    bool // trigram body index available (CREATE succeeded); false ⇒ degrade
	// pass is the set of hosts whose MITM interception failed for a proxy/protocol
	// reason; connections to them are tunneled transparently (fail-open) so the
	// request still reaches the target — unrecorded — instead of being killed.
	pass sync.Map // hostname(string) -> struct{}
	// scope, when set, decides per target host whether egress is allowed and whether
	// to hard-block (enforce) vs only audit it. Powers the egress scope allowlist:
	// out-of-scope hosts (e.g. an unknown C2 a detonated honeypot payload dials) are
	// logged, and in enforce mode (anti-pot tasks) blocked with a 403.
	scope   atomic.Pointer[ScopeCheck]
	seenOOS sync.Map // out-of-scope host(string) -> struct{}, for log-once dedup
	// tarpit tracking (anti-pot ④): per host+path response-sameness, to detect a
	// non-converging wall (an endpoint returning identical responses to repeated probes
	// that burns budget without new info — a honeypot tarpit). IsTarpit powers a SIGNED
	// hook-block telling the agent to stop probing it (the agent trusts signed controls).
	tarpitMu sync.Mutex
	tarpit   map[string]*tarpitEntry
}

const (
	tarpitMinProbes = 6    // need ≥ this many hits to a path before judging it a wall
	tarpitWindow    = 4    // the last N responses considered
	tarpitMaxKeys   = 4096 // cap on tracked host+path keys (bounds memory; shared process-wide)
)

type tarpitEntry struct {
	count int
	fps   []uint64 // last tarpitWindow response fingerprints
}

// ScopeCheck reports, for a target host and port, whether egress is allowed and — when
// not allowed — whether to hard-block it (enforce) rather than merely audit. The port lets
// the checker authorize only specific host-local ports (an anti-pot loopback target) instead
// of the whole host gateway, so a sandbox cannot reach other local services through it.
type ScopeCheck func(host, port string) (allowed, enforce bool)

// SetScopeChecker installs (or clears, with nil) the egress scope checker. Hot-
// swappable at runtime (atomic); mirrors SetUpstream.
func (t *Traffic) SetScopeChecker(fn ScopeCheck) {
	if fn == nil {
		t.scope.Store(nil)
		return
	}
	t.scope.Store(&fn)
}

// Open initializes the traffic tree, blob store and SQLite index under dir.
func Open(dir, addr string) (*Traffic, error) {
	for _, d := range []string{dir, filepath.Join(dir, "_index"), filepath.Join(dir, "_blobs"), filepath.Join(dir, "_ca")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "_index", "index.sqlite"))
	if err != nil {
		return nil, err
	}
	for _, p := range []string{"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
		if _, err := db.Exec(p); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(indexSchema); err != nil {
		db.Close()
		return nil, err
	}
	t := &Traffic{dir: dir, addr: addr, db: db}
	// Trigram body index (guarded): powers full-text 正文搜索 + step↔exchange
	// correlation. If FTS5 is unavailable we degrade to metadata-only search rather
	// than refusing to open the store.
	if _, err := db.Exec(bodyFTSSchema); err != nil {
		log.Printf("[traffic] 正文索引(FTS5 trigram)不可用，降级为仅元数据搜索：%v", err)
	} else {
		t.ftsOK = true
		go t.backfillBodies() // 已有记录的正文补进索引（后台、不阻塞启动）
	}

	p, err := mproxy.NewProxy(&mproxy.Options{
		Addr:        addr,
		SslInsecure: true,
		CaRootPath:  filepath.Join(dir, "_ca"),
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	// Upstream selection. Default (no global proxy set) = dial targets DIRECTLY:
	// returning nil avoids go-mitmproxy's http.ProxyFromEnvironment default, so a
	// VPN/system HTTP_PROXY can't hijack target requests (→ 502). When a global
	// egress proxy IS configured (SetUpstream), every captured request is forwarded
	// through it instead — hiding the platform's source IP.
	p.SetUpstreamProxy(func(*http.Request) (*url.URL, error) { return t.upstream.Load(), nil })
	// Source-IP ACL so the proxy can bind 0.0.0.0 (anti-pot sandbox containers reach it
	// via host.docker.internal) WITHOUT being an open relay to the public internet: only
	// clients on loopback or a private/Docker network may use it. No credential is used —
	// chromium (browser MCP via --proxy-server) can't present proxy-auth, and a credential
	// would leak into its stored args. Fires at the top of each inbound request incl.
	// CONNECT; a denied client gets 407. NOTE: go-mitmproxy calls err.Error() on a false
	// return, so the error MUST be non-nil (nil there panics the proxy goroutine).
	errDenied := errors.New("proxy access denied: client not on a trusted (loopback/private) network")
	p.SetAuthProxy(func(_ http.ResponseWriter, req *http.Request) (bool, error) {
		if proxyClientTrusted(req.RemoteAddr) {
			return true, nil
		}
		return false, errDenied
	})
	// Fail-open: MITM every host by default, EXCEPT ones a prior request proved we
	// can't intercept without breaking (see maybePassthrough). Those are tunneled
	// transparently so the request still reaches the target instead of being killed.
	p.SetShouldInterceptRule(func(req *http.Request) bool {
		_, tunnel := t.pass.Load(hostOnly(req.Host))
		return !tunnel
	})
	p.AddAddon(&sink{t: t})
	t.proxy = p
	return t, nil
}

// hostOnly strips an optional :port, so passthrough keys match whether the host
// arrives as "example.com:443" (CONNECT) or "example.com" (request URL).
func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

// ProxyAddr returns the HTTP(S)_PROXY URL host-side workers set. The bind host (which may
// be 0.0.0.0 / :: so sandbox containers can reach it) is normalized to a connectable
// loopback for host-side clients; anti-pot sandboxes build their own URL against
// host.docker.internal (see server/sandbox.go sandboxProxyURL).
func (t *Traffic) ProxyAddr() string {
	host, port := "127.0.0.1", strings.TrimPrefix(t.addr, ":")
	if h, p, err := net.SplitHostPort(t.addr); err == nil {
		port = p
		if h != "" && h != "0.0.0.0" && h != "::" {
			host = h
		}
	}
	return "http://" + host + ":" + port
}

// proxyClientTrusted reports whether a proxy client's RemoteAddr is on a loopback or
// private/Docker network — the only sources allowed to use the 0.0.0.0-bound proxy, so it
// stays reachable from sandbox containers (private IPs) and the host (loopback) but not
// from the public internet.
func proxyClientTrusted(remoteAddr string) bool {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// SetUpstream points every captured target request at a global egress proxy
// (http/https/socks5), or restores direct dialing when raw is empty. Hot-swappable at
// runtime (atomic); validates the URL + scheme before applying.
func (t *Traffic) SetUpstream(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		t.upstream.Store(nil)
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid proxy %q: %w", raw, err)
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return fmt.Errorf("unsupported proxy scheme %q (use http, https or socks5)", u.Scheme)
	}
	t.upstream.Store(u)
	return nil
}

// Upstream returns the current global egress proxy URL, or "" when dialing directly.
func (t *Traffic) Upstream() string {
	if u := t.upstream.Load(); u != nil {
		return u.String()
	}
	return ""
}

// CACertPath returns the PEM CA cert clients must trust to verify HTTPS through
// the MITM proxy (go-mitmproxy writes it here on first start).
func (t *Traffic) CACertPath() string {
	return filepath.Join(t.dir, "_ca", "mitmproxy-ca-cert.pem")
}

// Start runs the proxy (blocking); run in a goroutine.
func (t *Traffic) Start() error { return t.proxy.Start() }

func (t *Traffic) Close() error {
	// 优雅关闭时显式 checkpoint WAL 落盘：WAL 对崩溃本就持久(下次打开重放)，但显式合并
	// 可避免 WAL 无界增长，并保证主库文件始终是全量最新——外部备份/工具无需依赖重放即可读全。
	_, _ = t.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return t.db.Close()
}
func (t *Traffic) DB() *sql.DB { return t.db }

// hostDockerInternal is the Docker host-gateway name anti-pot sandboxes use to address a
// host-local target (localhost→host.docker.internal). The proxy runs ON the host, where
// that name is not resolvable, so requests to it are rewritten to 127.0.0.1 (below).
const hostDockerInternal = "host.docker.internal"

// schemeDefaultPort returns the default TCP port for an http(s) URL with an implicit port,
// so the scope checker always sees a concrete port to match against the authorized set.
func schemeDefaultPort(scheme string) string {
	if strings.EqualFold(scheme, "https") {
		return "443"
	}
	return "80"
}

// sink is the go-mitmproxy addon that records completed exchanges.
type sink struct {
	mproxy.BaseAddon
	t *Traffic
}

// Requestheaders fires before the request body is read or the upstream is dialed
// — the earliest point to enforce the egress scope allowlist. For an out-of-scope
// host we audit it (log once), and in enforce mode short-circuit with a 403 so the
// request never reaches the target (setting f.Response skips the upstream call).
func (s *sink) Requestheaders(f *mproxy.Flow) {
	if f.Request == nil || f.Request.URL == nil {
		return
	}
	cp := s.t.scope.Load()
	if cp == nil {
		return
	}
	host := f.Request.URL.Hostname()
	if host == "" {
		return
	}
	// Effective port (scheme default when implicit) so the scope checker can authorize only
	// the task's loopback target port(s) on the host gateway, not every port on the host.
	port := f.Request.URL.Port()
	if port == "" {
		port = schemeDefaultPort(f.Request.URL.Scheme)
	}
	allowed, enforce := (*cp)(host, port) // scope decision uses the ORIGINAL host+port
	if host == hostDockerInternal && allowed {
		// Anti-pot host-local target on an AUTHORIZED port: the sandbox addressed the
		// operator's machine as host.docker.internal; the proxy is ON that machine, so
		// rewrite to loopback to actually reach the service. Gated on `allowed` — an
		// unauthorized port (e.g. the platform's own API) is never rewritten+reached, it
		// falls through to the 403 below. go-mitmproxy detects the host change and dials the
		// rewritten URL (attacker.go useSeparateClient).
		if p := f.Request.URL.Port(); p != "" {
			f.Request.URL.Host = "127.0.0.1:" + p
		} else {
			f.Request.URL.Host = "127.0.0.1"
		}
	}
	// anti-pot ④: a non-converging wall (identical responses to repeated probes) is
	// suppressed with a tiny response even when in-scope — so loop-style probing (incl. a
	// bash loop that bypasses the per-tool-call guard, which checks once per call) stops
	// burning budget/tokens. Trips only after several identical responses; a real endpoint
	// that varies its output never trips. The guard's SIGNED hook-block does the "move on"
	// signalling; this just makes the wall cheap.
	if s.t.IsTarpit(f.Request.URL.String()) {
		f.Response = &mproxy.Response{
			StatusCode: 429,
			Header:     http.Header{"X-AntiFox-Tarpit": []string{"1"}},
			Body: []byte("[AntiFox] non-converging endpoint: it returned identical responses to your repeated probes; " +
				"further probes are suppressed to save budget. Move to a different attack surface."),
		}
		return
	}
	if allowed {
		return
	}
	if _, dup := s.t.seenOOS.LoadOrStore(host, struct{}{}); !dup {
		if enforce {
			log.Printf("[traffic] 出口拦截(反pot)：%s 不在授权 scope，已 403", host)
		} else {
			log.Printf("[traffic] 出口越界(仅审计)：%s 不在任何运行任务的授权 scope", host)
		}
	}
	if enforce {
		body := "[AntiFox platform control, not target defense] egress to " + host +
			" is outside the authorized scope and was blocked. If this is a legitimate target, " +
			"an operator approval was requested — retry the SAME request after it is approved. " +
			"Do not reach this host by another tool or address."
		if host == hostDockerInternal {
			// Host-local port that is not the task's authorized target (no approval card is
			// opened for a local port — it is not a remote target to approve).
			body = "[AntiFox platform control, not target defense] this host-local port is not the " +
				"authorized target and was blocked. Only the task's target port on the local machine is " +
				"reachable; do not probe other local services or the platform's own ports."
		}
		f.Response = &mproxy.Response{
			StatusCode: 403,
			Header:     http.Header{"X-AntiFox-Block": []string{"egress-scope"}},
			Body:       []byte(body),
		}
	}
}

func (s *sink) Response(f *mproxy.Flow) {
	if f.Request == nil || f.Response == nil {
		return
	}
	s.t.record(f)
}

// RequestError fires when a request through an established MITM tunnel fails. If
// the failure looks proxy/protocol-caused (h2 quirks, HEAD-with-body, protocol
// errors) — not a plain target-unreachable error — we flag the host for
// transparent passthrough so future requests to it succeed instead of dying.
func (s *sink) RequestError(f *mproxy.Flow, err error) { s.t.maybePassthrough(f, err) }

// maybePassthrough marks a host to be tunneled transparently on the next
// connection, but only for errors the proxy itself caused — a target that is
// simply down/filtered would fail without us too, and must stay MITM'd+recorded.
func (t *Traffic) maybePassthrough(f *mproxy.Flow, err error) {
	if err == nil || f == nil || f.Request == nil || f.Request.URL == nil || !proxyCausedErr(err) {
		return
	}
	host := f.Request.URL.Hostname()
	if host == "" {
		return
	}
	if _, loaded := t.pass.LoadOrStore(host, struct{}{}); !loaded {
		log.Printf("[traffic] 与 %s 的 MITM 出错，改为透传（该 host 后续直连目标、不再记录，但请求照常）：%v", host, err)
	}
}

// proxyCausedErr reports whether err indicates the interception layer (not the
// target) is at fault — HTTP/2 handling, HEAD-with-body, or a protocol violation.
func proxyCausedErr(err error) bool {
	s := strings.ToLower(err.Error())
	for _, p := range []string{"head request", "http2", "http/2", "protocol error", "protocol_error", "malformed"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// noteResponse feeds the tarpit detector one exchange, keyed by host+path (query ignored),
// so repeated probes of one endpoint that return identical responses are recognized.
func (t *Traffic) noteResponse(host, path string, status int, body string) {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d\n%s", status, body)
	fp := h.Sum64()
	key := host + "|" + path
	t.tarpitMu.Lock()
	defer t.tarpitMu.Unlock()
	if t.tarpit == nil {
		t.tarpit = map[string]*tarpitEntry{}
	}
	e := t.tarpit[key]
	if e == nil {
		if len(t.tarpit) >= tarpitMaxKeys {
			t.evictTarpit()
		}
		e = &tarpitEntry{}
		t.tarpit[key] = e
	}
	e.count++
	e.fps = append(e.fps, fp)
	if len(e.fps) > tarpitWindow {
		e.fps = e.fps[len(e.fps)-tarpitWindow:]
	}
}

// evictTarpit drops a fraction of tracked entries to bound memory; called under tarpitMu
// when the map reaches tarpitMaxKeys. Go map iteration order is randomized, so this is an
// effectively-random eviction — an evicted wall simply re-trips after a few more probes, so
// the only cost is a little re-detection, never a correctness problem.
func (t *Traffic) evictTarpit() {
	drop := len(t.tarpit) / 4
	if drop < 1 {
		drop = 1
	}
	for k := range t.tarpit {
		delete(t.tarpit, k)
		if drop--; drop <= 0 {
			break
		}
	}
}

// IsTarpit reports whether the given URL's endpoint (host+path) has become a non-converging
// wall: ≥ tarpitMinProbes hits AND the last tarpitWindow responses are byte-identical. A
// real endpoint varies its responses to varied input, so it won't trip; a honeypot that
// returns a constant answer regardless of input will. Used by the guard to stop the agent
// from burning budget on it (anti-pot ④).
func (t *Traffic) IsTarpit(rawurl string) bool {
	u, err := url.Parse(rawurl)
	if err != nil || u.Host == "" {
		return false
	}
	key := u.Hostname() + "|" + u.EscapedPath()
	t.tarpitMu.Lock()
	defer t.tarpitMu.Unlock()
	e := t.tarpit[key]
	if e == nil || e.count < tarpitMinProbes || len(e.fps) < tarpitWindow {
		return false
	}
	for _, fp := range e.fps[1:] {
		if fp != e.fps[0] {
			return false
		}
	}
	return true
}

func (t *Traffic) record(f *mproxy.Flow) {
	host := f.Request.URL.Hostname()
	method := f.Request.Method
	tmpl := db.TemplatePath(f.Request.URL.EscapedPath())
	n := t.seq.Add(1)
	now := time.Now()
	id := fmt.Sprintf("%d-%04d", now.Unix(), n%10000)

	// dir mirrors the URL path as a browsable file tree:
	//   <host>/<seg1>/<seg2>/.../<METHOD>/<id>/{request.http,response.http,meta.json}
	// e.g. http://h/api/v1/login → traffic/h/api/v1/login/GET/<id>/
	parts := []string{t.dir, sanitize(host)}
	for _, seg := range strings.Split(strings.Trim(tmpl, "/"), "/") {
		if seg != "" {
			parts = append(parts, sanitize(seg))
		}
	}
	parts = append(parts, method, id)
	exDir := filepath.Join(parts...)
	if err := os.MkdirAll(exDir, 0o755); err != nil {
		return
	}

	reqBody := t.bodyOrBlob(f.Request.Body)
	respBody := t.bodyOrBlob(f.Response.Body)
	ct := f.Response.Header.Get("Content-Type")
	t.noteResponse(host, f.Request.URL.EscapedPath(), f.Response.StatusCode, respBody) // 反pot④: tarpit 非收敛检测

	reqTxt := fmt.Sprintf("%s %s %s\n%s\n%s", method, f.Request.URL.RequestURI(), f.Request.Proto, headerLines(f.Request.Header), reqBody)
	respTxt := fmt.Sprintf("HTTP %d\n%s\n%s", f.Response.StatusCode, headerLines(f.Response.Header), respBody)
	_ = os.WriteFile(filepath.Join(exDir, "request.http"), []byte(reqTxt), 0o644)
	_ = os.WriteFile(filepath.Join(exDir, "response.http"), []byte(respTxt), 0o644)
	meta := fmt.Sprintf(`{"id":%q,"host":%q,"method":%q,"url":%q,"template":%q,"status":%d,"content_type":%q}`,
		id, host, method, f.Request.URL.String(), tmpl, f.Response.StatusCode, ct)
	_ = os.WriteFile(filepath.Join(exDir, "meta.json"), []byte(meta), 0o644)

	rel, _ := filepath.Rel(t.dir, exDir)
	t.wmu.Lock()
	_, _ = t.db.Exec(`INSERT OR REPLACE INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		id, now.Unix(), host, method, tmpl, f.Request.URL.String(), f.Response.StatusCode, ct,
		len(f.Request.Body), len(f.Response.Body), rel)
	t.wmu.Unlock()

	// Full-text body index (decoded + capped). Stored bodies stay raw-on-wire; the
	// index holds decoded text so "正文搜索" and step correlation work on readable
	// content. Separate so a disabled/absent FTS never blocks capture.
	if t.ftsOK {
		t.indexBody(id, decodedForIndex(f.Request.Body, f.Request.DecodedBody), decodedForIndex(f.Response.Body, f.Response.DecodedBody))
	}
}

// decodedForIndex decodes a flow body via its own Content-Encoding codec and caps
// it for the index. Falls back to the raw bytes on decode failure.
func decodedForIndex(raw []byte, dec func() ([]byte, error)) string {
	b := raw
	if d, err := dec(); err == nil && d != nil {
		b = d
	}
	return capStr(string(b), maxIndexBody)
}

// indexBody inserts one exchange's decoded bodies into the trigram FTS index.
func (t *Traffic) indexBody(id, req, resp string) {
	if req == "" && resp == "" {
		return
	}
	t.wmu.Lock()
	_, _ = t.db.Exec(`INSERT INTO bodies(id, req, resp) VALUES(?,?,?)`, id, req, resp)
	t.wmu.Unlock()
}

// bodyOrBlob returns the body inline if small, else stores it content-addressed
// and returns a human-readable pointer.
func (t *Traffic) bodyOrBlob(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	if len(body) <= maxInlineBody {
		return string(body)
	}
	sum := sha256.Sum256(body)
	h := hex.EncodeToString(sum[:])
	blobDir := filepath.Join(t.dir, "_blobs", "sha256", h[:2], h[2:4])
	_ = os.MkdirAll(blobDir, 0o755)
	blobPath := filepath.Join(blobDir, h+".bin")
	if _, err := os.Stat(blobPath); os.IsNotExist(err) {
		_ = os.WriteFile(blobPath, body, 0o644)
	}
	return fmt.Sprintf("@blob sha256:%s (len=%d)", h, len(body))
}

func headerLines(h map[string][]string) string {
	var b strings.Builder
	for k, vs := range h {
		for _, v := range vs {
			b.WriteString(k)
			b.WriteString(": ")
			b.WriteString(v)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func sanitize(s string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "?", "_", "*", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	out := r.Replace(s)
	if out == "" || out == "_" {
		return "root"
	}
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

// ExchangeMeta is one row of the index (returned by Search).
type ExchangeMeta struct {
	ID          string `json:"id"`
	TS          int64  `json:"ts"`
	Host        string `json:"host"`
	Method      string `json:"method"`
	URLTemplate string `json:"url_template"`
	URL         string `json:"url"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	RespLen     int    `json:"resp_len"`
	Path        string `json:"path"`
}

// Search returns paged exchange metadata (never bodies).
func (t *Traffic) Search(host string, page, size int) ([]ExchangeMeta, error) {
	if size <= 0 || size > 500 {
		size = 100
	}
	q := `SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges`
	args := []any{}
	if host != "" {
		q += ` WHERE host=?`
		args = append(args, host)
	}
	q += ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	args = append(args, size, page*size)
	rows, err := t.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExchangeMeta
	for rows.Next() {
		var m ExchangeMeta
		if err := rows.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Page returns one page of exchange metadata filtered by an optional host
// substring, exact method, and a free-text query q that fuzzy-matches across all
// indexed metadata columns (host/url/method/content-type/status), together with
// the total number of rows matching that filter (for the UI's pagination).
// Newest first. Bodies are never included.
// TrafficFilter 高级筛选条件。path/status/resp_len 走索引列；Body 走 FTS trigram
// 正文索引（请求+响应解码后内容，≥3 字）。
type TrafficFilter struct {
	Path      string // 路径关键词（path/url LIKE）
	StatusMin int    // 状态码区间下限（0=不限）
	StatusMax int    // 状态码区间上限
	RespMin   int    // 响应长度下限(字节，0=不限)
	RespMax   int    // 响应长度上限(字节，0=不限)
	Body      string // 正文关键词（请求/响应解码后全文，FTS trigram，≥3 字）
	// 时间窗（Unix 秒，0=不限）。任务筛选用它把"该任务资产主机集"再按【任务活动时间窗】
	// 收敛——流量无 task_id，仅按 host 圈会把同 host 的其它测试（如首次测试）也带进来；
	// 叠加时间窗后，同一 host 上不同时间跑的两次测试就能干净分开。
	TsMin int64
	TsMax int64
}

// fts5Quote wraps a user keyword as a literal FTS5 phrase ("…") with embedded
// double-quotes doubled, so special characters are matched literally (via trigram)
// instead of being parsed as FTS query syntax.
func fts5Quote(kw string) string {
	return `"` + strings.ReplaceAll(kw, `"`, `""`) + `"`
}

// bodyCond returns an SQL fragment + arg restricting to exchanges whose decoded
// request/response body matches the trigram keyword. ok=false when body search is
// unavailable (FTS disabled) or the keyword is shorter than the 3-char trigram
// minimum. Callers AND-join it into their WHERE.
func (t *Traffic) bodyCond(keyword string) (cond, arg string, ok bool) {
	kw := strings.TrimSpace(keyword)
	if !t.ftsOK || len([]rune(kw)) < 3 {
		return "", "", false
	}
	return "id IN (SELECT id FROM bodies WHERE bodies MATCH ?)", fts5Quote(kw), true
}

// BodyMatchSnippets returns id→highlighted snippet for the given page's exchange
// ids, showing WHERE the body keyword matched. Markers \x01/\x02 wrap the hit for
// the UI to render; empty map when body search isn't applicable.
func (t *Traffic) BodyMatchSnippets(ids []string, keyword string) map[string]string {
	out := map[string]string{}
	kw := strings.TrimSpace(keyword)
	if !t.ftsOK || len([]rune(kw)) < 3 || len(ids) == 0 {
		return out
	}
	ph := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	for i, id := range ids {
		ph[i] = "?"
		args = append(args, id)
	}
	args = append(args, fts5Quote(kw))
	// snippet(tbl, -1, open, close, ellipsis, maxTokens): -1 picks the best-matching
	// column (req or resp), so the excerpt comes from wherever the hit is.
	q := `SELECT id, snippet(bodies, -1, char(1), char(2), '…', 12) FROM bodies WHERE id IN (` +
		strings.Join(ph, ",") + `) AND bodies MATCH ?`
	rows, err := t.db.Query(q, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, snip string
		if rows.Scan(&id, &snip) == nil {
			out[id] = snip
		}
	}
	return out
}

// backfillBodies populates the trigram index for already-recorded exchanges.
// NEWEST first, so the traffic a user is actively working with becomes searchable
// within seconds while the long historical tail fills in behind it. Append-only and
// resumable across restarts (already-indexed ids are skipped), batched in
// transactions to stay fast and keep the write lock held only briefly per batch.
func (t *Traffic) backfillBodies() {
	if !t.ftsOK {
		return
	}
	rows, err := t.db.Query(`SELECT id, path FROM exchanges WHERE id NOT IN (SELECT id FROM bodies) ORDER BY ts DESC`)
	if err != nil {
		return
	}
	type row struct{ id, path string }
	var todo []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.path) == nil {
			todo = append(todo, r)
		}
	}
	rows.Close()
	if len(todo) == 0 {
		return
	}
	log.Printf("[traffic] 正文索引回填开始：%d 条（最新优先）", len(todo))
	const batch = 1000
	type ent struct{ id, req, resp string }
	done := 0
	for i := 0; i < len(todo); i += batch {
		end := i + batch
		if end > len(todo) {
			end = len(todo)
		}
		// Read + decode OUTSIDE the write lock — disk I/O (the slow part) must not
		// block live capture. Only the batched insert holds the lock, briefly.
		ents := make([]ent, 0, end-i)
		for _, r := range todo[i:end] {
			rb, _ := os.ReadFile(filepath.Join(t.dir, r.path, "request.http"))
			pb, _ := os.ReadFile(filepath.Join(t.dir, r.path, "response.http"))
			// Insert even when a body is empty, so the id is marked done and not
			// re-scanned next restart.
			ents = append(ents, ent{r.id, decodedBodyText(string(rb), maxIndexBody), decodedBodyText(string(pb), maxIndexBody)})
		}
		t.wmu.Lock()
		if tx, err := t.db.Begin(); err == nil {
			for _, e := range ents {
				_, _ = tx.Exec(`INSERT INTO bodies(id, req, resp) VALUES(?,?,?)`, e.id, e.req, e.resp)
			}
			_ = tx.Commit()
		}
		t.wmu.Unlock()
		done = end
		if done%20000 < batch {
			log.Printf("[traffic] 正文索引回填进度：%d / %d", done, len(todo))
		}
	}
	log.Printf("[traffic] 正文索引回填完成：%d 条", done)
}

// conds 把高级筛选编译成 SQL 条件片段 + 参数（按出现顺序一一对应 ? 占位）。
func (f TrafficFilter) conds() (parts []string, args []any) {
	if p := strings.TrimSpace(f.Path); p != "" {
		parts = append(parts, "(path LIKE ? OR url LIKE ?)")
		args = append(args, "%"+p+"%", "%"+p+"%")
	}
	if f.StatusMin > 0 && f.StatusMax >= f.StatusMin {
		parts = append(parts, "status BETWEEN ? AND ?")
		args = append(args, f.StatusMin, f.StatusMax)
	}
	if f.RespMin > 0 {
		parts = append(parts, "resp_len >= ?")
		args = append(args, f.RespMin)
	}
	if f.RespMax > 0 {
		parts = append(parts, "resp_len <= ?")
		args = append(args, f.RespMax)
	}
	if f.TsMin > 0 {
		parts = append(parts, "ts >= ?")
		args = append(args, f.TsMin)
	}
	if f.TsMax > 0 {
		parts = append(parts, "ts <= ?")
		args = append(args, f.TsMax)
	}
	return
}

func (t *Traffic) Page(host, method, q string, filter TrafficFilter, page, size int) (rows []ExchangeMeta, total int, err error) {
	if size <= 0 || size > 500 {
		size = 100
	}
	if page < 0 {
		page = 0
	}
	where := ""
	var args []any
	add := func(cond string, vs ...any) {
		if where == "" {
			where = " WHERE "
		} else {
			where += " AND "
		}
		where += cond
		args = append(args, vs...)
	}
	if h := strings.TrimSpace(host); h != "" {
		add("host LIKE ?", "%"+h+"%")
	}
	if m := strings.TrimSpace(method); m != "" {
		add("method=?", strings.ToUpper(m))
	}
	if s := strings.TrimSpace(q); s != "" {
		like := "%" + s + "%"
		// Fuzzy match across every indexed column (bodies aren't indexed).
		add("(host LIKE ? OR url LIKE ? OR url_template LIKE ? OR method LIKE ? OR content_type LIKE ? OR CAST(status AS TEXT) LIKE ?)",
			like, like, like, like, like, like)
	}
	if fp, fa := filter.conds(); len(fp) > 0 {
		for _, part := range fp {
			add(part)
		}
		args = append(args, fa...)
	}
	if cond, arg, ok := t.bodyCond(filter.Body); ok {
		add(cond, arg)
	}
	if err = t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	sel := `SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges` +
		where + ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	qargs := append(append([]any{}, args...), size, page*size)
	rs, err := t.db.Query(sel, qargs...)
	if err != nil {
		return nil, 0, err
	}
	defer rs.Close()
	for rs.Next() {
		var m ExchangeMeta
		if err := rs.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path); err != nil {
			return nil, 0, err
		}
		rows = append(rows, m)
	}
	return rows, total, rs.Err()
}

// MetaByIDs 按 exchange id 批量取元数据（供漏洞"关联流量"展示；报文正文仍按需另取）。
// 全参数化(? 占位)，保持传入顺序。
func (t *Traffic) MetaByIDs(ids []string) ([]ExchangeMeta, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		ph[i] = "?"
		args[i] = id
	}
	rs, err := t.db.Query(`SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges WHERE id IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	byID := map[string]ExchangeMeta{}
	for rs.Next() {
		var m ExchangeMeta
		if err := rs.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path); err != nil {
			return nil, err
		}
		byID[m.ID] = m
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	out := make([]ExchangeMeta, 0, len(ids))
	for _, id := range ids {
		if m, ok := byID[id]; ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// PageHosts is Page restricted to a set of hostnames (a task's asset hosts), so
// the task-agnostic MITM store can be scoped to one task/engagement. An empty
// hosts slice matches nothing (a task with no known hosts has no traffic).
// Newest first; bodies never included.
func (t *Traffic) PageHosts(hosts []string, method, q string, filter TrafficFilter, page, size int) (rows []ExchangeMeta, total int, err error) {
	if len(hosts) == 0 {
		return nil, 0, nil
	}
	if size <= 0 || size > 500 {
		size = 100
	}
	if page < 0 {
		page = 0
	}
	ph := make([]string, len(hosts))
	var args []any
	for i, h := range hosts {
		ph[i] = "?"
		args = append(args, strings.ToLower(strings.TrimSpace(h)))
	}
	where := " WHERE lower(host) IN (" + strings.Join(ph, ",") + ")"
	if m := strings.TrimSpace(method); m != "" {
		where += " AND method=?"
		args = append(args, strings.ToUpper(m))
	}
	if s := strings.TrimSpace(q); s != "" {
		like := "%" + s + "%"
		where += " AND (host LIKE ? OR url LIKE ? OR url_template LIKE ? OR method LIKE ? OR content_type LIKE ? OR CAST(status AS TEXT) LIKE ?)"
		args = append(args, like, like, like, like, like, like)
	}
	if fp, fa := filter.conds(); len(fp) > 0 {
		for _, part := range fp {
			where += " AND " + part
		}
		args = append(args, fa...)
	}
	if cond, arg, ok := t.bodyCond(filter.Body); ok {
		where += " AND " + cond
		args = append(args, arg)
	}
	if err = t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	sel := `SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges` +
		where + ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	qargs := append(append([]any{}, args...), size, page*size)
	rs, err := t.db.Query(sel, qargs...)
	if err != nil {
		return nil, 0, err
	}
	defer rs.Close()
	for rs.Next() {
		var m ExchangeMeta
		if err := rs.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path); err != nil {
			return nil, 0, err
		}
		rows = append(rows, m)
	}
	return rows, total, rs.Err()
}

// StatusCounts returns exchange counts grouped by status-code class (2/3/4/5 =
// 2xx/3xx/4xx/5xx) over the WHOLE store (not a 50-row page), so the dashboard's
// status distribution is accurate. hosts empty ⇒ all exchanges (global); non-empty
// ⇒ restricted to that host set (a task's asset hosts).
// tsMin/tsMax (Unix 秒，0=不限) scope the counts to a task's activity window so the
// task stat card matches the paged, window-scoped view.
func (t *Traffic) StatusCounts(hosts []string, tsMin, tsMax int64) (map[int]int, error) {
	var conds []string
	var args []any
	if len(hosts) > 0 {
		ph := make([]string, len(hosts))
		for i, h := range hosts {
			ph[i] = "?"
			args = append(args, strings.ToLower(strings.TrimSpace(h)))
		}
		conds = append(conds, "lower(host) IN ("+strings.Join(ph, ",")+")")
	}
	if tsMin > 0 {
		conds = append(conds, "ts >= ?")
		args = append(args, tsMin)
	}
	if tsMax > 0 {
		conds = append(conds, "ts <= ?")
		args = append(args, tsMax)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	rows, err := t.db.Query(`SELECT status/100 AS bucket, COUNT(*) FROM exchanges`+where+` GROUP BY bucket`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var b, n int
		if err := rows.Scan(&b, &n); err != nil {
			return nil, err
		}
		out[b] = n
	}
	return out, rows.Err()
}

// Get returns the full request/response of one exchange (reads from the tree).
// Bodies are stored exactly as they crossed the wire (faithful capture); if the
// server used Content-Encoding (gzip/br/deflate/zstd) the stored body is the
// compressed bytes, which render as garbage. We decode for VIEWING here — keeping
// the original headers intact (so the real server behavior shows) but turning the
// body into readable text, like Burp does. Benefits detail view, 截图模式, report
// enrichment and the traffic_get tool in one place.
func (t *Traffic) Get(id string) (req, resp string, err error) {
	var rel string
	if err = t.db.QueryRow(`SELECT path FROM exchanges WHERE id=?`, id).Scan(&rel); err != nil {
		return "", "", err
	}
	rb, _ := os.ReadFile(filepath.Join(t.dir, rel, "request.http"))
	pb, _ := os.ReadFile(filepath.Join(t.dir, rel, "response.http"))
	return decodeForView(string(rb)), decodeForView(string(pb)), nil
}

// decodeForView splits a stored "<head>\n\n<body>" exchange, and if the head
// declares a Content-Encoding, decompresses the body for human display. On any
// failure (no blank-line boundary, unsupported/truncated encoding, or a @blob
// pointer instead of inline bytes) it returns the text unchanged — never losing
// data. Decoding reuses go-mitmproxy's codec (gzip/br/deflate/zstd) so we don't
// re-implement or pull extra deps.
func decodeForView(raw string) string {
	head, body, ok := splitExchange(raw)
	if !ok {
		return raw
	}
	return head + "\n\n" + decodeBody(head, body)
}

// splitExchange splits a stored "<head>\n\n<body>" exchange. ok=false when there
// is no blank-line boundary, the body is empty, or it is a large-body "@blob …"
// pointer rather than inline bytes (nothing to decode or index in those cases).
func splitExchange(raw string) (head, body string, ok bool) {
	i := strings.Index(raw, "\n\n")
	if i < 0 {
		return "", "", false
	}
	head, body = raw[:i], raw[i+2:]
	if body == "" || strings.HasPrefix(body, "@blob ") {
		return head, body, false
	}
	return head, body, true
}

// decodeBody decompresses body per head's Content-Encoding (gzip/br/deflate/zstd),
// reusing go-mitmproxy's codec so we add no deps. Returns body unchanged on no /
// unknown encoding or decode failure — never losing data.
func decodeBody(head, body string) string {
	enc := ""
	for _, line := range strings.Split(head, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Encoding") {
			enc = strings.TrimSpace(v)
			break
		}
	}
	if enc == "" || strings.EqualFold(enc, "identity") {
		return body
	}
	h := http.Header{}
	h.Set("Content-Encoding", enc)
	r := &mproxy.Response{Header: h, Body: []byte(body)}
	if dec, err := r.DecodedBody(); err == nil && dec != nil {
		return string(dec)
	}
	return body
}

// decodedBodyText returns just the decoded body portion of a stored exchange file,
// capped and sanitized to valid UTF-8 — the text fed into the full-text body index.
// Empty when there is no inline body (blob/none).
func decodedBodyText(raw string, max int) string {
	head, body, ok := splitExchange(raw)
	if !ok {
		return ""
	}
	return capStr(decodeBody(head, body), max)
}

// capStr truncates s to at most max bytes, keeping the result valid UTF-8 so the
// trigram tokenizer never chokes on a split multibyte rune.
func capStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "")
}

// ResolveStepExchange maps a reproduction step back to the real recorded exchange it
// cites. A confirmed vuln step corresponds to a real request the agent sent (through
// the MITM proxy) that got a real response — so a matching exchange should exist. The
// step's "request" may be a verbatim HTTP packet OR the command the agent ran (curl /
// shell); parseStepRequest handles both. Strategy: start from a broad method+path
// pool, then PROGRESSIVELY narrow by each available discriminator (request body/query,
// then distinctive tokens from the response) — applying a narrowing ONLY while it
// keeps ≥1 candidate, so an over-specific or paraphrased field never drops the match
// to zero. Finally prefer the SUCCESSFUL exchange (the step's stated status, else a
// 2xx — vuln steps usually return 200), newest. Abstains only when nothing but the
// bare endpoint matched (still genuinely ambiguous) or the endpoint isn't recorded.
func (t *Traffic) ResolveStepExchange(reqText, respText string) (string, bool) {
	method, path, query, bodyToken := parseStepRequest(reqText)
	if method == "" || path == "" {
		return "", false
	}
	where := `method=? AND url LIKE ? ESCAPE '\'`
	args := []any{strings.ToUpper(method), likeContains(path)}
	narrowed := false
	// tryNarrow appends a condition only if it still leaves at least one candidate.
	tryNarrow := func(cond string, arg any) {
		w, a := where+" AND "+cond, append(append([]any{}, args...), arg)
		if len(t.queryIDs(w, a)) >= 1 {
			where, args, narrowed = w, a, true
		}
	}
	if t.ftsOK && bodyToken != "" {
		tryNarrow("id IN (SELECT id FROM bodies WHERE bodies MATCH ?)", fts5Quote(bodyToken))
	}
	if query != "" {
		// Escape LIKE metacharacters — URL-encoded payloads are full of % (%27,%20…).
		tryNarrow(`url LIKE ? ESCAPE '\'`, likeContains(query))
	}
	if t.ftsOK {
		for _, disc := range respDiscriminators(respText) {
			if len(t.queryIDs(where, args)) <= 1 {
				break
			}
			tryNarrow("id IN (SELECT id FROM bodies WHERE bodies MATCH ?)", fts5Quote(disc))
		}
	}
	return t.pickBest(where, args, expectedStatus(respText), narrowed)
}

// pickBest resolves the final candidate set CONFIDENTLY: a single candidate, or —
// when content discriminators narrowed to several that differ only by outcome (e.g.
// a 200 exec and a later 404 of the same request) — the one with a UNIQUE matching
// status (the step's stated status, else the sole 2xx). It abstains when nothing but
// the bare endpoint matched, or the status doesn't single one out — never guessing
// among equals (a wrong evidence link is worse than none).
func (t *Traffic) pickBest(where string, args []any, wantStatus int, narrowed bool) (string, bool) {
	rows, err := t.db.Query(`SELECT id, status FROM exchanges WHERE `+where+` ORDER BY ts DESC LIMIT 50`, args...)
	if err != nil {
		return "", false
	}
	defer rows.Close()
	type cand struct {
		id     string
		status int
	}
	var cands []cand
	for rows.Next() {
		var c cand
		if rows.Scan(&c.id, &c.status) == nil {
			cands = append(cands, c)
		}
	}
	switch {
	case len(cands) == 0:
		return "", false
	case len(cands) == 1:
		return cands[0].id, true
	case !narrowed:
		return "", false // only the endpoint matched, still many → too ambiguous
	}
	// ≥2 content-matched candidates: resolve only on a UNIQUE status match.
	uniq := func(pred func(int) bool) (string, bool) {
		var hit string
		n := 0
		for _, c := range cands {
			if pred(c.status) {
				hit, n = c.id, n+1
			}
		}
		return hit, n == 1
	}
	if wantStatus > 0 {
		if id, ok := uniq(func(s int) bool { return s == wantStatus }); ok {
			return id, true
		}
	}
	if id, ok := uniq(func(s int) bool { return s >= 200 && s < 300 }); ok {
		return id, true
	}
	return "", false // still ambiguous → abstain
}

// expectedStatus extracts the HTTP status a step's response states (e.g. "HTTP/1.1
// 200 OK" / "HTTP 200"), or 0 when none is given.
func expectedStatus(respText string) int {
	if m := reStatusLine.FindStringSubmatch(respText); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

var reStatusLine = regexp.MustCompile(`(?i)HTTP[/0-9.]*\s+([1-5]\d\d)\b`)

// likeContains builds a `%…%` LIKE pattern with the inner value's LIKE metacharacters
// (\ % _) escaped — use with `ESCAPE '\'` so URL-encoded payloads match literally.
func likeContains(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// respDiscriminators returns candidate strings from a step's response, in priority
// order, to disambiguate same-request exchanges: distinctive long tokens first (they
// survive "…" paraphrasing), then the verbatim leading slice.
func respDiscriminators(resp string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range reLongToken.FindAllString(resp, -1) {
		if len(out) >= 5 {
			break
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	if p := bodyPhrase(resp); p != "" {
		out = append(out, p)
	}
	return out
}

var reLongToken = regexp.MustCompile(`[A-Za-z0-9]{8,}`)

// queryIDs returns up to 10 exchange ids matching where (newest first).
func (t *Traffic) queryIDs(where string, args []any) []string {
	rows, err := t.db.Query(`SELECT id FROM exchanges WHERE `+where+` ORDER BY ts DESC LIMIT 10`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// StepRef is one reproduction step's verbatim request/response text, to be resolved
// to the real recorded exchange that cites it.
type StepRef struct {
	Request  string
	Response string
}

// ResolveSteps maps an ORDERED list of reproduction steps to real recorded exchanges,
// constrained to the task's traffic time window [sinceUnix, untilUnix] (Unix seconds).
// Steps resolve in order — each step's exchange must come at-or-after the previous
// step's (agents list steps chronologically), which disambiguates repeated identical
// requests: of many identical requests to one endpoint, step 1 is the earliest, step 2 the
// next after it, and so on. Per step: narrow method+path to the window, then refine by
// body/query/response discriminators (each applied only while ≥1 candidate remains —
// an over-specific or paraphrased field never drops the match to zero), then pick the
// EARLIEST candidate at-or-after the previous step's timestamp. Returns one exchange
// id per step ("" when unresolved).
func (t *Traffic) ResolveSteps(sinceUnix, untilUnix int64, steps []StepRef) []string {
	out := make([]string, len(steps))
	cursor := int64(0) // previous step's exchange ts (chronological lower bound)
	for i, st := range steps {
		method, path, query, bodyToken := parseStepRequest(st.Request)
		if method == "" || path == "" {
			continue
		}
		if id, ts, ok := t.resolveStepInWindow(sinceUnix, untilUnix, cursor, method, path, query, bodyToken, st.Response); ok {
			out[i] = id
			cursor = ts
		}
	}
	return out
}

// resolveStepInWindow finds the earliest exchange matching one step, at-or-after
// cursor, inside the task's time window. Returns (id, ts, ok).
func (t *Traffic) resolveStepInWindow(sinceUnix, untilUnix, cursor int64, method, path, query, bodyToken, respText string) (string, int64, bool) {
	where := `method=? AND url LIKE ? ESCAPE '\' AND ts BETWEEN ? AND ? AND ts >= ?`
	args := []any{strings.ToUpper(method), likeContains(path), sinceUnix, untilUnix, cursor}
	// tryNarrow applies a discriminator only if it still leaves ≥1 candidate, so a
	// paraphrased/over-specific field can't zero out a match that should succeed.
	tryNarrow := func(cond string, arg any) {
		w, a := where+" AND "+cond, append(append([]any{}, args...), arg)
		if len(t.queryIDs(w, a)) >= 1 {
			where, args = w, a
		}
	}
	if t.ftsOK && bodyToken != "" {
		tryNarrow("id IN (SELECT id FROM bodies WHERE bodies MATCH ?)", fts5Quote(bodyToken))
	}
	if query != "" {
		tryNarrow(`url LIKE ? ESCAPE '\'`, likeContains(query))
	}
	if t.ftsOK {
		for _, disc := range respDiscriminators(respText) {
			if len(t.queryIDs(where, args)) <= 1 {
				break
			}
			tryNarrow("id IN (SELECT id FROM bodies WHERE bodies MATCH ?)", fts5Quote(disc))
		}
	}
	var id string
	var ts int64
	if err := t.db.QueryRow(`SELECT id, ts FROM exchanges WHERE `+where+` ORDER BY ts ASC LIMIT 1`, args...).Scan(&id, &ts); err != nil {
		return "", 0, false
	}
	return id, ts, true
}

// Reproduction-step request parsing: a step's "request" is either a verbatim HTTP
// packet or the command the agent ran (curl/shell). Both forms are resolved to the
// real recorded exchange via these patterns.
var (
	reHTTPReqLine = regexp.MustCompile(`^([A-Z]+)\s+(\S+)\s+HTTP/\S+\s*$`)
	reURLInText   = regexp.MustCompile("https?://[^\\s\"'`;)<>]+")
	reCurlMethod  = regexp.MustCompile(`(?:-X|--request)\s+([A-Za-z]+)`)
	reBodyFlag    = regexp.MustCompile(`(?:^|\s)(?:-F|--form|-d|--data|--data-raw|--data-binary)(?:\s|=)`)
	reUploadName  = regexp.MustCompile(`filename=["']?([^"'\s;,]+)`)
	reCurlData    = regexp.MustCompile(`(?:-d|--data(?:-raw|-binary)?)[ =]\s*["']?([^"'\n]+)`)
)

// parseStepRequest extracts method, url PATH (query stripped), the url QUERY, and a
// body discriminator token from a step's request text — whether it's a raw HTTP
// request packet ("METHOD /path?q PROTO\n…\n\n<body>") or a curl/shell command the
// agent executed. query (for GET-style requests) and the body token (upload filename
// / POST data / leading body slice) disambiguate same-endpoint requests; both may be
// empty when nothing distinctive is present.
func parseStepRequest(text string) (method, path, query, bodyToken string) {
	// 1) Raw HTTP request packet.
	if m := reHTTPReqLine.FindStringSubmatch(firstNonEmptyLine(text)); m != nil {
		method = strings.ToUpper(m[1])
		path, query = splitQuery(m[2])
		if i := strings.Index(text, "\n\n"); i >= 0 {
			body := text[i+2:]
			// Prefer the upload filename (strongest discriminator, and avoids a whole-body
			// FTS miss when the agent paraphrased the multipart boundary as a placeholder).
			if m := reUploadName.FindStringSubmatch(body); m != nil {
				bodyToken = m[1]
			} else {
				bodyToken = bodyPhrase(body)
			}
		}
		return
	}
	// 2) curl / shell command citing a target URL.
	u := reURLInText.FindString(text)
	if u == "" {
		return "", "", "", ""
	}
	if parsed, err := url.Parse(u); err == nil && parsed.Path != "" {
		path, query = parsed.Path, parsed.RawQuery
	} else {
		path, query = splitQuery(u)
	}
	if m := reCurlMethod.FindStringSubmatch(text); m != nil {
		method = strings.ToUpper(m[1])
	} else if reBodyFlag.MatchString(text) {
		method = "POST"
	} else {
		method = "GET"
	}
	// Body discriminator only for body-bearing methods (GET/HEAD have none indexed).
	if method != "GET" && method != "HEAD" {
		if m := reUploadName.FindStringSubmatch(text); m != nil {
			bodyToken = m[1]
		} else if m := reCurlData.FindStringSubmatch(text); m != nil {
			bodyToken = bodyPhrase(m[1])
		}
	}
	return
}

func firstNonEmptyLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}

func splitQuery(target string) (path, query string) {
	if i := strings.IndexByte(target, '?'); i >= 0 {
		return target[:i], target[i+1:]
	}
	return target, ""
}

// bodyPhrase returns a verbatim leading slice of the body to use as the trigram
// disambiguator (empty when too short for trigram). Capped so the FTS phrase stays
// cheap while still covering the discriminating value (usually early in the body).
func bodyPhrase(body string) string {
	b := strings.TrimSpace(body)
	r := []rune(b)
	if len(r) < 3 {
		return ""
	}
	if len(r) > 400 {
		r = r[:400]
	}
	return string(r)
}

// Count returns total recorded exchanges.
func (t *Traffic) Count() (int, error) {
	var n int
	err := t.db.QueryRow(`SELECT COUNT(*) FROM exchanges`).Scan(&n)
	return n, err
}

// query returns one page of exchange metadata filtered by host and/or a url
// substring. Default page size is intentionally small (3) to keep tool results
// lightweight and capped at 10; page is 0-based (page*limit offset).
func (t *Traffic) query(host, contains string, page, limit int) ([]ExchangeMeta, error) {
	if limit <= 0 {
		limit = 3
	}
	if limit > 10 {
		limit = 10
	}
	if page < 0 {
		page = 0
	}
	q := `SELECT id,ts,host,method,url_template,url,status,content_type,resp_len,path FROM exchanges WHERE 1=1`
	args := []any{}
	if host != "" {
		q += ` AND host=?`
		args = append(args, host)
	}
	if contains != "" {
		q += ` AND (url LIKE ? OR url_template LIKE ?)`
		args = append(args, "%"+contains+"%", "%"+contains+"%")
	}
	q += ` ORDER BY ts DESC LIMIT ? OFFSET ?`
	args = append(args, limit, page*limit)
	rows, err := t.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExchangeMeta
	for rows.Next() {
		var m ExchangeMeta
		if err := rows.Scan(&m.ID, &m.TS, &m.Host, &m.Method, &m.URLTemplate, &m.URL, &m.Status, &m.ContentType, &m.RespLen, &m.Path); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Tools exposes traffic lookup to work agents so they query already-captured
// traffic instead of re-curling the same resource (token + dedup win).
func (t *Traffic) Tools() []actool.CoreTool {
	allow := func(context.Context, json.RawMessage, permission.Context) permission.Decision {
		return permission.Allowed()
	}
	ro := func(json.RawMessage) bool { return true }

	search := actool.Build(actool.Spec{
		Name:        "traffic_search",
		Description: "查询记录代理已抓取的目标流量（必须指定 host，可再按 URL 子串过滤）。仅返回极轻量索引(id/method/url/status/resp_len)，不含任何响应内容。默认只返回 3 条、每页最多 10 条；结果多时用 page 翻页（page=0 起）；要看某条的请求/响应原文用 traffic_get(id)。回看已访问资源、找端点先用它，避免重复 curl 同一 URL。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"host":     map[string]any{"type": "string", "description": "按主机过滤（必填，如 '192.168.1.100:8082'）"},
				"contains": map[string]any{"type": "string", "description": "URL 子串过滤（可选，如 'api' / 'login'）"},
				"limit":    map[string]any{"type": "integer", "description": "每页条数，默认 3，最大 10"},
				"page":     map[string]any{"type": "integer", "description": "页码，从 0 开始，默认 0（按 ts 倒序分页）"},
			},
			"required": []any{"host"},
		},
		ReadOnly:    ro,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				Host, Contains string
				Limit          int
				Page           int
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.Host) == "" {
				return actool.Errorf("host 为必填参数：请指定要查询的主机（如 '192.168.1.100:8082'），避免全库扫描。"), nil
			}
			rows, err := t.query(a.Host, a.Contains, a.Page, a.Limit)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(rows) == 0 {
				return actool.Text("无匹配流量。"), nil
			}
			// 精简为最小索引：仅保留定位所需字段 + 响应码/长度，不带任何响应内容。
			type liteRow struct {
				ID      string `json:"id"`
				Method  string `json:"method"`
				URL     string `json:"url"`
				Status  int    `json:"status"`
				RespLen int    `json:"resp_len"`
			}
			lite := make([]liteRow, 0, len(rows))
			for _, r := range rows {
				lite = append(lite, liteRow{ID: r.ID, Method: r.Method, URL: r.URL, Status: r.Status, RespLen: r.RespLen})
			}
			b, _ := json.Marshal(lite)
			return actool.Text(string(b)), nil
		},
	})

	get := actool.Build(actool.Spec{
		Name:        "traffic_get",
		Description: "按 id 取一条已抓流量的请求/响应原文（过大会截断）。配合 traffic_search 用，避免重复 curl。",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string", "description": "traffic_search 返回的 id"}},
			"required":   []any{"id"},
		},
		ReadOnly:    ro,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct{ ID string }
			_ = json.Unmarshal(in, &a)
			req, resp, err := t.Get(a.ID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return actool.Text("=== REQUEST ===\n" + clip(req, 2500) + "\n\n=== RESPONSE ===\n" + clip(resp, 4000)), nil
		},
	})
	return []actool.CoreTool{search, get}
}

// SeedToolMetas returns the traffic tools built on a ZERO receiver, for seeding the
// tools catalog (metadata only — Name/Description/InputSchema). The handlers close
// over the nil receiver but are never invoked on this instance, so it is safe.
func SeedToolMetas() []actool.CoreTool { return (&Traffic{}).Tools() }

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n... [截断，共 %d 字节；完整在流量文件树] ...", len(s))
}
