package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"antifox/db"
	"antifox/intercept"
)

type spacesHTTPFixture struct {
	t     *testing.T
	s     *Server
	h     http.Handler
	token string
}

// Every pooled connection uses a per-test search_path. Never migrate or clean
// shared public tables. Direct construction avoids New's MCP discovery,
// environment LLM configuration, scheduler and network enrichment workers.
func newSpacesHTTPFixture(t *testing.T) *spacesHTTPFixture {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("ANTIFOX_SPACES_TEST_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("ANTIFOX_PG_DSN"))
	}
	if dsn == "" {
		t.Skip("set ANTIFOX_SPACES_TEST_DSN or ANTIFOX_PG_DSN for isolated-schema PostgreSQL tests")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	if err := admin.Ping(); err != nil {
		t.Fatalf("dedicated spaces test PostgreSQL: %v", err)
	}
	schema := fmt.Sprintf("server_spaces_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(`CREATE SCHEMA "` + schema + `"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Only this generated, previously created schema is ever dropped.
		if !strings.HasPrefix(schema, "server_spaces_test_") {
			t.Fatal("unexpected cleanup schema")
		}
		if _, err := admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	pg, err := db.Open(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Close() })
	if err := pg.BootstrapRBAC("", false); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	m := &Manager{dir: dir, pg: pg, assets: pg.Assets(), tasks: map[string]*Task{}, interceptor: intercept.New(pg)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &Server{m: m, ctx: ctx, dataDir: dir, jwtKey: []byte("spaces-test-signing-key-32-bytes-long"),
		chatCancel: map[string]context.CancelFunc{}, triggerQ: map[string][]triggeredRun{}}
	s.engine = NewEngine(m)
	t.Cleanup(func() {
		for _, task := range m.List() {
			s.engine.removeTask(task.ID)
		}
	})
	mux := http.NewServeMux()
	s.registerSpaceRoutes(mux)
	mux.HandleFunc("GET /api/tasks", s.listTasks)
	mux.HandleFunc("POST /api/tasks", s.createTask)
	mux.HandleFunc("GET /api/tasks/{id}", s.getTask)
	mux.HandleFunc("PUT /api/active", s.setActive)
	mux.HandleFunc("GET /api/exploration/frontier", s.frontier)
	mux.HandleFunc("GET /api/intercept/pending", s.interceptListPending)
	mux.HandleFunc("GET /api/intercept/pending/{id}", s.interceptGetOne)
	mux.HandleFunc("POST /api/intercept/pending/{id}/decide", s.interceptDecide)
	mux.HandleFunc("GET /api/intercept/history", s.interceptHistory)
	mux.HandleFunc("GET /api/intercept/task/{taskID}", s.interceptListTaskItems)
	f := &spacesHTTPFixture{t: t, s: s, h: s.requireAuth(s.withResearchSpace(mux))}
	f.token = f.userToken("admin", []string{db.RBACRoleAdmin})
	return f
}

func (f *spacesHTTPFixture) userToken(name string, roles []string) string {
	f.t.Helper()
	u, err := f.s.m.pg.CreateRBACUser("spaces-test-"+name, "", "unused", true, roles)
	if err != nil {
		f.t.Fatal(err)
	}
	tok, err := signJWT(f.s.jwtKey, u.ID, u.Username)
	if err != nil {
		f.t.Fatal(err)
	}
	return tok
}

func (f *spacesHTTPFixture) request(token, method, path string, sid int64, body any, want int, out any) *httptest.ResponseRecorder {
	f.t.Helper()
	var b bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&b).Encode(body); err != nil {
			f.t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, &b)
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if sid > 0 {
		r.Header.Set("X-Space-ID", strconv.FormatInt(sid, 10))
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Errorf("%s %s (space=%d): status=%d want=%d body=%s", method, path, sid, w.Code, want, w.Body.String())
	}
	if out != nil && w.Code == want {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			f.t.Fatalf("decode %s: %v (%s)", path, err, w.Body.String())
		}
	}
	return w
}
func (f *spacesHTTPFixture) do(method, path string, sid int64, body any, want int, out any) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.request(f.token, method, path, sid, body, want, out)
}
func (f *spacesHTTPFixture) space(name string) db.Space {
	f.t.Helper()
	var out db.Space
	f.do("POST", "/api/spaces", 0, map[string]string{"name": name, "goal": "fixture goal", "description": "fixture description"}, 201, &out)
	if out.ID <= 0 {
		f.t.Fatal("space was not created")
	}
	return out
}
func spacePath(id int64) string { return fmt.Sprintf("/api/spaces/%d", id) }
func (f *spacesHTTPFixture) record(sid int64, title string) db.ResearchRecord {
	f.t.Helper()
	var out db.ResearchRecord
	f.do("POST", spacePath(sid)+"/records", 0, db.ResearchRecord{Kind: "chain", Title: title, Content: "version one"}, 201, &out)
	if out.ID <= 0 {
		f.t.Fatal("record was not created")
	}
	return out
}

func TestSpacesHTTPCRUDRecordsRelationsOverview(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a := f.space("alpha")
	b := f.space("beta")
	var spaces []db.Space
	f.do("GET", "/api/spaces", 0, nil, 200, &spaces)
	if len(spaces) != 3 {
		t.Fatalf("spaces list includes legacy plus two new spaces: %+v", spaces)
	}
	var got db.Space
	// The path wins even over a valid, different selected space.
	f.do("GET", spacePath(a.ID), b.ID, nil, 200, &got)
	if got.ID != a.ID {
		t.Fatalf("path scope lost to header: %+v", got)
	}
	a.Name = "renamed"
	f.do("PUT", spacePath(a.ID), b.ID, a, 200, &got)
	if got.ID != a.ID || got.Name != "renamed" {
		t.Fatalf("space update: %+v", got)
	}
	f.do("POST", "/api/spaces", 0, map[string]string{"name": " "}, 400, nil)
	f.do("GET", "/api/spaces/not-an-id", 0, nil, 400, nil)
	f.do("GET", "/api/spaces/999999999", 0, nil, 404, nil)
	x := f.record(a.ID, "candidate chain")
	y := f.record(a.ID, "supporting chain")
	var rec db.ResearchRecord
	rp := fmt.Sprintf("%s/records/%d", spacePath(a.ID), x.ID)
	f.do("GET", rp, b.ID, nil, 200, &rec)
	if rec.SpaceID != a.ID || rec.Title != x.Title {
		t.Fatalf("record: %+v", rec)
	}
	stale := x
	x.Content = "version two"
	x.Epistemic = "verified"
	f.do("PUT", rp, 0, x, 200, &rec)
	if rec.Revision != 2 || rec.Content != "version two" {
		t.Fatalf("updated record: %+v", rec)
	}
	f.do("PUT", rp, 0, stale, 409, nil)
	var history []db.ResearchRecord
	f.do("GET", rp+"/history", 0, nil, 200, &history)
	if len(history) != 1 || history[0].Content != "version one" {
		t.Fatalf("history: %+v", history)
	}
	var page db.Page[db.ResearchRecord]
	f.do("GET", spacePath(a.ID)+"/records?kind=chain&q=candidate&limit=1", 0, nil, 200, &page)
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != x.ID {
		t.Fatalf("record filter: %+v", page)
	}
	var rel db.Relation
	f.do("POST", spacePath(a.ID)+"/relations", 0, db.Relation{SourceID: x.ID, TargetID: y.ID, Relation: "supports"}, 201, &rel)
	if rel.ID <= 0 || rel.Status != "candidate" {
		t.Fatalf("created relation: %+v", rel)
	}
	rel.Status = "confirmed"
	rel.Description = "checked"
	relp := fmt.Sprintf("%s/relations/%d", spacePath(a.ID), rel.ID)
	f.do("PUT", relp, 0, rel, 200, &rel)
	var rels db.Page[db.Relation]
	f.do("GET", spacePath(a.ID)+"/relations?status=confirmed", 0, nil, 200, &rels)
	if rels.Total != 1 || len(rels.Items) != 1 || rels.Items[0].Description != "checked" {
		t.Fatalf("relations: %+v", rels)
	}
	var overview db.SpaceOverview
	f.do("GET", spacePath(a.ID)+"/overview", b.ID, nil, 200, &overview)
	if overview.Space.ID != a.ID || overview.Counts["records"] != 2 || overview.Counts["confirmed_relations"] != 1 {
		t.Fatalf("overview: %+v", overview)
	}
	f.do("DELETE", relp, 0, nil, 204, nil)
	f.do("GET", spacePath(a.ID)+"/relations", 0, nil, 200, &rels)
	if rels.Total != 0 {
		t.Fatalf("relation not deleted: %+v", rels)
	}
	f.do("DELETE", rp, 0, nil, 204, nil)
	f.do("GET", rp, 0, nil, 404, nil)
	f.do("DELETE", spacePath(a.ID), b.ID, nil, 200, nil)
	f.do("GET", spacePath(a.ID), 0, nil, 404, nil)
	f.do("GET", spacePath(b.ID), 0, nil, 200, nil)
}

func TestSpacesHTTPCrossSpaceObjects(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a := f.space("owner")
	b := f.space("other")
	x := f.record(a.ID, "private")
	y := f.record(a.ID, "related")
	z := f.record(b.ID, "other")
	var rel db.Relation
	f.do("POST", spacePath(a.ID)+"/relations", 0, db.Relation{SourceID: x.ID, TargetID: y.ID, Relation: "supports"}, 201, &rel)
	for _, tc := range []struct {
		method, suffix string
		body           any
	}{
		{"GET", fmt.Sprintf("/records/%d", x.ID), nil},
		{"PUT", fmt.Sprintf("/records/%d", x.ID), x},
		{"DELETE", fmt.Sprintf("/records/%d", x.ID), nil},
		{"GET", fmt.Sprintf("/records/%d/history", x.ID), nil},
		{"PUT", fmt.Sprintf("/relations/%d", rel.ID), rel},
		{"DELETE", fmt.Sprintf("/relations/%d", rel.ID), nil},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) { f.do(tc.method, spacePath(b.ID)+tc.suffix, a.ID, tc.body, 404, nil) })
	}
	f.do("POST", spacePath(b.ID)+"/relations", 0, db.Relation{SourceID: z.ID, TargetID: x.ID, Relation: "supports"}, 400, nil)
	var records db.Page[db.ResearchRecord]
	f.do("GET", spacePath(b.ID)+"/records", 0, nil, 200, &records)
	if records.Total != 1 || len(records.Items) != 1 || records.Items[0].ID != z.ID {
		t.Fatalf("foreign records leaked: %+v", records)
	}
	var rels db.Page[db.Relation]
	f.do("GET", spacePath(b.ID)+"/relations", 0, nil, 200, &rels)
	if rels.Total != 0 {
		t.Fatalf("foreign relations leaked: %+v", rels)
	}
	f.do("GET", fmt.Sprintf("%s/records/%d", spacePath(a.ID), x.ID), 0, nil, 200, nil)
	owned, err := f.s.m.pg.GetRelation(a.ID, rel.ID)
	if err != nil || owned == nil {
		t.Fatalf("cross-space operation damaged relation: %+v %v", owned, err)
	}
}

func TestSpacesHTTPTaskScopeAndCreationSource(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a := f.space("selected")
	b := f.space("old-active")
	old, err := f.s.m.CreateTaskInSpace(b.ID, "old", "old", "old goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/tasks", nil}, {"POST", "/api/tasks", map[string]string{"description": "no scope"}},
		{"GET", "/api/tasks/" + old.ID, nil}, {"GET", "/api/exploration/frontier?task=active", nil},
	} {
		f.do(tc.method, tc.path, 0, tc.body, 400, nil)
	}
	f.do("GET", "/api/tasks/"+old.ID, a.ID, nil, 404, nil)
	f.do("PUT", "/api/active", a.ID, map[string]string{"id": old.ID}, 404, nil)
	f.do("GET", "/api/exploration/frontier?task="+old.ID, a.ID, nil, 404, nil)
	var list struct {
		Tasks  []TaskDTO `json:"tasks"`
		Active string    `json:"active"`
	}
	f.do("GET", "/api/tasks", a.ID, nil, 200, &list)
	if len(list.Tasks) != 0 || list.Active != "" {
		t.Fatalf("global active escaped scope: %+v", list)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Space-ID", strconv.FormatInt(a.ID, 10))
	if got := f.s.resolveTask(r, "active"); got != nil {
		t.Fatalf("active resolved foreign task %s", got.ID)
	}
	var task Task
	// A JSON space_id cannot override the request's container or old active task.
	f.do("POST", "/api/tasks", a.ID, map[string]any{"name": "created", "description": "offline fixture", "goal": "verify fixture", "space_id": b.ID}, 201, &task)
	if task.SpaceID != a.ID || task.ID == old.ID || task.ExpID <= 0 {
		t.Fatalf("task source: %+v", task)
	}
	var sid int64
	if err := f.s.m.pg.QueryRow(`SELECT space_id FROM explorations WHERE id=$1`, task.ExpID).Scan(&sid); err != nil || sid != a.ID {
		t.Fatalf("exploration source space=%d err=%v", sid, err)
	}
	f.do("GET", "/api/tasks/"+task.ID, a.ID, nil, 200, nil)
	f.do("GET", "/api/tasks/"+task.ID, b.ID, nil, 404, nil)
	f.do("GET", "/api/tasks", a.ID, nil, 200, &list)
	if len(list.Tasks) != 1 || list.Active != task.ID {
		t.Fatalf("task listing: %+v", list)
	}
	if f.s.engine.Ready() {
		t.Fatal("fixture unexpectedly configured LLM")
	}
	// createTask seeds goals asynchronously. Wait before schema cleanup.
	deadline := time.Now().Add(3 * time.Second)
	for {
		var n int
		if err := f.s.m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1 AND kind='goal'`, task.ExpID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 && f.s.engine.Started(task.ID) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("offline task initialization did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSpacesHTTPPermissions(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a := f.space("permissions")
	for _, perm := range []string{"task:read", "task:write", "task:delete"} {
		role := "spaces-" + strings.ReplaceAll(perm, ":", "-")
		if _, err := f.s.m.pg.UpsertRBACRole(role, role, "", db.RBACScopeAll, []string{perm}); err != nil {
			t.Fatal(err)
		}
		tok := f.userToken(role, []string{role})
		for _, tc := range []struct {
			method, path, required string
			body                   any
			allowed                int
		}{
			{"GET", "/api/spaces", "task:read", nil, 200},
			{"GET", spacePath(a.ID) + "/records", "task:read", nil, 200},
			{"GET", spacePath(a.ID) + "/overview", "task:read", nil, 200},
			{"POST", "/api/spaces", "task:write", map[string]string{"name": "created by " + role}, 201},
			{"PUT", spacePath(a.ID), "task:write", a, 200},
			{"POST", spacePath(a.ID) + "/records", "task:write", db.ResearchRecord{Kind: "clue", Title: "allowed"}, 201},
			{"DELETE", "/api/spaces/999999999", "task:delete", nil, 404},
			{"DELETE", spacePath(a.ID) + "/records/999999999", "task:delete", nil, 404},
		} {
			want := 403
			if perm == tc.required {
				want = tc.allowed
			}
			f.request(tok, tc.method, tc.path, 0, tc.body, want, nil)
		}
		if perm == "task:delete" {
			record := f.record(a.ID, "delete permission")
			f.request(tok, "DELETE", fmt.Sprintf("%s/records/%d", spacePath(a.ID), record.ID), 0, nil, 204, nil)
			disposable := f.space("delete permission")
			f.request(tok, "DELETE", spacePath(disposable.ID), 0, nil, 200, nil)
		}
	}
	f.request("", "GET", "/api/spaces", 0, nil, 401, nil)
}

func TestSpacesHTTPDeleteCancelsAndRemovesOwnedFiles(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a := f.space("delete")
	b := f.space("keep")
	own, err := f.s.m.CreateTaskInSpace(a.ID, "owned", "fixture", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	keep, err := f.s.m.CreateTaskInSpace(b.ID, "keep", "fixture", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	nid, err := own.Store.AddNode(db.KindFinding, map[string]any{"summary": "fixture finding"}, 0, "confirmed", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	keepNID, err := keep.Store.AddNode(db.KindFinding, map[string]any{"summary": "keep finding"}, 0, "confirmed", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := f.s.m.pg.ForSpace(a.ID).CreateConversation("auto", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	taskCtx, taskCancel := context.WithCancel(f.s.ctx)
	defer taskCancel()
	f.s.chatCancel[own.ID] = taskCancel
	convCtx, convCancel := context.WithCancel(f.s.ctx)
	defer convCancel()
	f.s.chatCancel[f.s.convBusyKey(conv.ID)] = convCancel
	loopCtx, loopCancel := context.WithCancel(f.s.ctx)
	defer loopCancel()
	f.s.engine.loops.Store(own.ID, loopCancel)
	f.s.engine.started.Store(own.ID, true)
	execCtx := f.s.engine.execContextFor(f.s.ctx, own.ID)
	f.s.m.mu.Lock()
	f.s.m.active = own.ID
	f.s.m.mu.Unlock()
	keepCtx, keepCancel := context.WithCancel(f.s.ctx)
	defer keepCancel()
	f.s.chatCancel[keep.ID] = keepCancel
	f.s.triggerQ["auto"] = []triggeredRun{{spaceID: a.ID}, {spaceID: b.ID}}
	// Screenshot upload actually writes dataDir/report_assets/evidence/<nodeID>,
	// not dataDir/spaces/<spaceID>. Generated report paths live in reports.path.
	screenshot := filepath.Join(f.s.evidenceDir(nid), "screenshot.png")
	keepScreenshot := filepath.Join(f.s.evidenceDir(keepNID), "keep.png")
	reportPath := filepath.Join(f.s.dataDir, "reports", "owned.md")
	keepReport := filepath.Join(f.s.dataDir, "reports", "keep.md")
	spaceFile := filepath.Join(f.s.m.dir, "spaces", strconv.FormatInt(a.ID, 10), "fixture")
	for _, p := range []string{screenshot, keepScreenshot, reportPath, keepReport, spaceFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ownID, _ := strconv.ParseInt(own.ID, 10, 64)
	keepID, _ := strconv.ParseInt(keep.ID, 10, 64)
	if _, err := f.s.m.pg.ForSpace(a.ID).AddReport(ownID, "fixture", "owned.md", reportPath, 7, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.m.pg.ForSpace(b.ID).AddReport(keepID, "fixture", "keep.md", keepReport, 7, ""); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Deleted int64    `json:"deleted"`
		Tasks   int      `json:"deleted_tasks"`
		Errors  []string `json:"file_cleanup_errors"`
	}
	f.do("DELETE", spacePath(a.ID), 0, nil, 200, &result)
	if result.Deleted != a.ID || result.Tasks != 1 || len(result.Errors) != 0 {
		t.Fatalf("delete response: %+v", result)
	}
	for name, ctx := range map[string]context.Context{"task chat": taskCtx, "conversation": convCtx, "engine loop": loopCtx, "engine execution": execCtx} {
		if ctx.Err() == nil {
			t.Errorf("%s handle was not cancelled", name)
		}
	}
	if keepCtx.Err() != nil {
		t.Fatal("other-space handle cancelled")
	}
	if _, ok := f.s.m.Task(own.ID); ok {
		t.Error("deleted task handle retained")
	}
	if _, ok := f.s.m.Task(keep.ID); !ok {
		t.Error("other-space task handle removed")
	}
	if f.s.engine.Started(own.ID) {
		t.Error("deleted task engine started handle retained")
	}
	if f.s.m.ActiveTask() != nil {
		t.Error("deleted task active reference retained")
	}
	if q := f.s.triggerQ["auto"]; len(q) != 1 || q[0].spaceID != b.ID {
		t.Errorf("trigger cleanup: %+v", q)
	}
	for _, p := range []string{screenshot, reportPath, spaceFile} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("owned generated file remains: %s (%v)", p, err)
		}
	}
	for _, p := range []string{keepScreenshot, keepReport} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("other-space file changed: %s (%v)", p, err)
		}
	}
	for _, table := range []string{"tasks", "explorations", "reports", "conversations", "research_records", "research_relations"} {
		var n int
		if err := f.s.m.pg.QueryRow(`SELECT count(*) FROM `+table+` WHERE space_id=$1`, a.ID).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s cleanup count=%d err=%v", table, n, err)
		}
	}
	f.do("GET", spacePath(a.ID), 0, nil, 404, nil)
	f.do("GET", spacePath(b.ID), 0, nil, 200, nil)
}

func TestSpacesHTTPInterceptScope(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a, b := f.space("intercept owner"), f.space("other intercept")
	own, err := f.s.m.CreateTaskInSpace(a.ID, "own", "fixture", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := f.s.m.CreateTaskInSpace(b.ID, "foreign", "fixture", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	rule, err := f.s.m.pg.CreateInterceptRule("offline approval", "tool_name", "string", "fixture", "ask", "", 0, true, false, 0, "deny")
	if err != nil {
		t.Fatal(err)
	}
	makePending := func(taskID string) int64 {
		t.Helper()
		id, err := f.s.m.pg.CreateInterceptPending(rule.ID, 0, taskID, "fixture", "fixture_tool", []byte(`{"fixture":true}`))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	ownID, otherID := makePending(own.ID), makePending(foreign.ID)
	path := fmt.Sprintf("/api/intercept/pending/%d", otherID)
	f.do("GET", "/api/intercept/pending", 0, nil, 400, nil)
	f.do("GET", path, a.ID, nil, 404, nil)
	f.do("POST", path+"/decide", a.ID, map[string]string{"decision": "allowed"}, 404, nil)
	var pending db.InterceptPending
	f.do("GET", path, b.ID, nil, 200, &pending)
	if pending.ID != otherID || pending.Status != "pending" {
		t.Fatalf("foreign decision mutated pending: %+v", pending)
	}
	var list struct {
		Pending []db.InterceptPending `json:"pending"`
	}
	f.do("GET", "/api/intercept/pending", a.ID, nil, 200, &list)
	if len(list.Pending) != 1 || list.Pending[0].ID != ownID {
		t.Fatalf("pending scope: %+v", list)
	}
	var history struct {
		Items []db.InterceptApprovalRow `json:"items"`
	}
	f.do("GET", "/api/intercept/history", a.ID, nil, 200, &history)
	if len(history.Items) != 1 || history.Items[0].ID != ownID {
		t.Fatalf("history scope: %+v", history)
	}
	f.do("GET", "/api/intercept/task/"+foreign.ID, a.ID, nil, 404, nil)
	f.do("GET", "/api/intercept/task/"+own.ID, a.ID, nil, 200, &history)
	if len(history.Items) != 1 || history.Items[0].ID != ownID {
		t.Fatalf("task history scope: %+v", history)
	}
	f.do("POST", fmt.Sprintf("/api/intercept/pending/%d/decide", ownID), a.ID, map[string]string{"decision": "allowed"}, 200, nil)
	f.do("GET", fmt.Sprintf("/api/intercept/pending/%d", ownID), a.ID, nil, 200, &pending)
	if pending.Status != "allowed" {
		t.Fatalf("own decision did not persist: %+v", pending)
	}
	f.do("GET", "/api/intercept/history", b.ID, nil, 200, &history)
	if len(history.Items) != 1 || history.Items[0].ID != otherID {
		t.Fatalf("foreign history scope: %+v", history)
	}
}

func TestSpacesHTTPEvidenceOutlivesTask(t *testing.T) {
	f := newSpacesHTTPFixture(t)
	a, b := f.space("evidence"), f.space("other")
	task, err := f.s.m.CreateTaskInSpace(a.ID, "evidence", "fixture", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	nodeID, err := task.Store.AddNode(db.KindFinding, map[string]any{"summary": "captured finding"}, 0, "confirmed", "system", nil)
	if err != nil {
		t.Fatal(err)
	}
	image := []byte("PNG fixture image")
	path := filepath.Join(f.s.evidenceDir(nodeID), "captured.png")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, image, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.m.pg.CreateFindingEvidence(nodeID, "captured.png", "caption", 0); err != nil {
		t.Fatal(err)
	}
	var page db.Page[db.ResearchRecord]
	f.do("GET", spacePath(a.ID)+"/records?kind=evidence", 0, nil, 200, &page)
	if page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("evidence mirror: %+v", page)
	}
	rec := page.Items[0]
	if rec.SourceNodeID == nil || *rec.SourceNodeID != nodeID {
		t.Fatalf("evidence provenance: %+v", rec)
	}
	route := fmt.Sprintf("%s/records/%d/file", spacePath(a.ID), rec.ID)
	w := f.do("GET", route, b.ID, nil, 200, nil)
	if !bytes.Equal(w.Body.Bytes(), image) {
		t.Fatalf("evidence file content: %q", w.Body.Bytes())
	}
	id, _ := strconv.ParseInt(task.ID, 10, 64)
	if err := f.s.m.pg.ForSpace(a.ID).DeleteTask(id); err != nil {
		t.Fatal(err)
	}
	f.s.m.mu.Lock()
	delete(f.s.m.tasks, task.ID)
	f.s.m.active = ""
	f.s.m.mu.Unlock()
	w = f.do("GET", route, 0, nil, 200, nil)
	if !bytes.Equal(w.Body.Bytes(), image) {
		t.Fatal("task deletion changed retained evidence file")
	}
	f.do("GET", fmt.Sprintf("%s/records/%d/file", spacePath(b.ID), rec.ID), a.ID, nil, 404, nil)
	f.do("DELETE", spacePath(a.ID), 0, nil, 200, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("deleted task screenshot remains after space deletion: %v", err)
	}
}
