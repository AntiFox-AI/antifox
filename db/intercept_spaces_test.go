package db

import (
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// TestInterceptSpaces verifies persisted approval visibility in an isolated PostgreSQL schema.
func TestInterceptSpaces(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(ok bool, msg string) {
		t.Helper()
		if !ok {
			t.Fatal(msg)
		}
	}
	conn, err := sql.Open("pgx", testDSN(t))
	must(err)
	conn.SetMaxOpenConns(1)
	if err = conn.Ping(); err != nil {
		conn.Close()
		t.Skipf("postgres unavailable: %v", err)
	}
	schema := fmt.Sprintf("intercept_space_test_%d", time.Now().UnixNano())
	_, err = conn.Exec(`CREATE SCHEMA ` + schema)
	must(err)
	t.Cleanup(func() {
		_, e := conn.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		if e != nil {
			t.Error(e)
		}
		conn.Close()
	})
	_, err = conn.Exec(`SET search_path TO ` + schema)
	must(err)
	_, err = conn.Exec(schemaSQL)
	must(err)
	for _, table := range []string{"tasks", "explorations", "conversations"} {
		_, err = conn.Exec(`ALTER TABLE ` + table + ` ADD COLUMN IF NOT EXISTS space_id BIGINT NOT NULL DEFAULT 1`)
		must(err)
	}
	d := &DB{DB: conn}
	a, b := d.ForSpace(1), d.ForSpace(2)
	check(d.SpaceID() == 1 && a.SpaceID() == 1 && b.SpaceID() == 2, "immutable spaces")

	ta, err := a.CreateTask("a", "a", "goal", "", nil, 0)
	must(err)
	tb, err := b.CreateTask("b", "b", "goal", "", nil, 0)
	must(err)
	ca, err := a.CreateConversation("auto", "a", nil)
	must(err)
	cb, err := b.CreateConversation("auto", "b", nil)
	must(err)
	rule, err := d.CreateInterceptRule("test", "tool_name", "string", "tool", "ask", "", 0, true, false, 0, "")
	must(err)
	pa, err := d.CreateInterceptPending(rule.ID, 0, fmt.Sprint(ta.ID), "agent", "tool", []byte(`{}`))
	must(err)
	pb, err := d.CreateInterceptPending(rule.ID, 0, fmt.Sprint(tb.ID), "agent", "tool", []byte(`{}`))
	must(err)
	pca, err := d.CreateInterceptPending(rule.ID, ca.ID, "", "agent", "tool", []byte(`{}`))
	must(err)
	pcb, err := d.CreateInterceptPending(rule.ID, cb.ID, "", "agent", "tool", []byte(`{}`))
	must(err)
	legacy, err := d.CreateInterceptPending(rule.ID, 0, "", "agent", "tool", []byte(`{}`))
	must(err)
	mixed, err := d.CreateInterceptPending(rule.ID, ca.ID, fmt.Sprint(tb.ID), "agent", "tool", []byte(`{}`))
	must(err)
	for _, tc := range []struct {
		scope  *DB
		ids    []int64
		hidden []int64
	}{{a, []int64{pa, pca, legacy}, []int64{pb, pcb, mixed}}, {b, []int64{pb, pcb}, []int64{pa, pca, legacy, mixed}}} {
		rows, err := tc.scope.ListPendingIntercepts()
		must(err)
		check(len(rows) == len(tc.ids), "pending list size")
		history, err := tc.scope.ListAllIntercepts(100)
		must(err)
		check(len(history) == len(tc.ids), "history list size")
		for _, id := range tc.ids {
			p, err := tc.scope.GetInterceptPending(id)
			must(err)
			check(p != nil, "own pending")
		}
		for _, id := range tc.hidden {
			p, err := tc.scope.GetInterceptPending(id)
			must(err)
			check(p == nil, "cross/mixed pending")
			must(tc.scope.DecideInterceptPendingForSpace(id, "denied"))
		}
	}
	rows, err := a.ListTaskIntercepts(fmt.Sprint(tb.ID))
	must(err)
	check(len(rows) == 0, "cross task items")
	rows, err = b.ListTaskIntercepts(fmt.Sprint(tb.ID))
	must(err)
	check(len(rows) == 1, "own task items excludes mixed")
	p, err := b.GetInterceptPending(pb)
	must(err)
	check(p.Status == "pending", "cross decision blocked")
	must(b.DecideInterceptPendingForSpace(pb, "allowed"))
	p, err = b.GetInterceptPending(pb)
	must(err)
	check(p.Status == "allowed", "own decision")
	must(d.DecideInterceptPending(pcb, "timeout"))
	p, err = b.GetInterceptPending(pcb)
	must(err)
	check(p.Status == "timeout", "global timeout compatible")
	t.Log("pending/history/task/get/decide preserve task/conversation scope and legacy platform visibility")
}
