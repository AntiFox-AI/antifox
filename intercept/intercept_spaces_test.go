package intercept

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"
	"time"

	"antifox/db"
)

// The shared interceptor must discover ownership from persisted sources so an
// approval card in space 2 is not silently written through the default space.
func TestHandleAskConversationSpace(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config: %v", err)
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err = conn.Ping(); err != nil {
		conn.Close()
		t.Skipf("postgres unavailable: %v", err)
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	schema := fmt.Sprintf("intercept_ask_space_test_%d", time.Now().UnixNano())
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
	raw, err := os.ReadFile("../db/schema.sql")
	must(err)
	_, err = conn.Exec(string(raw))
	must(err)
	for _, table := range []string{"tasks", "explorations", "conversations"} {
		_, err = conn.Exec(`ALTER TABLE ` + table + ` ADD COLUMN IF NOT EXISTS space_id BIGINT NOT NULL DEFAULT 1`)
		must(err)
	}
	pg := &db.DB{DB: conn}
	two := pg.ForSpace(2)
	conv, err := two.CreateConversation("auto", "space two", nil)
	must(err)
	task, err := pg.CreateTask("one", "one", "one", "", nil, 0)
	must(err)
	rule, err := pg.CreateInterceptRule("ask", "tool_name", "string", "tool", "ask", "", 0, true, false, 0, "")
	must(err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ic := New(pg)
	if ic.HandleAsk(ctx, conv.ID, Decision{RuleID: rule.ID}, "tool", []byte(`{}`)) {
		t.Fatal("cancelled ask unexpectedly allowed")
	}
	rows, err := two.ListAllIntercepts(10)
	must(err)
	if len(rows) != 1 || rows[0].Status != "denied" {
		t.Fatalf("space 2 approval: %+v", rows)
	}
	activities, _, err := two.ConvActivityList(conv.ID, 0, 10)
	must(err)
	if len(activities) != 1 || activities[0].Kind != "intercept_request" {
		t.Fatalf("space 2 inline card: %+v", activities)
	}
	rows, err = pg.ListAllIntercepts(10)
	must(err)
	if len(rows) != 0 {
		t.Fatal("space 1 sees space 2 approval")
	}
	mixed := WithTaskContext(ctx, fmt.Sprint(task.ID), "agent", nil)
	if ic.HandleAsk(mixed, conv.ID, Decision{RuleID: rule.ID}, "tool", []byte(`{}`)) {
		t.Fatal("mixed sources allowed")
	}
	rows, err = two.ListAllIntercepts(10)
	must(err)
	if len(rows) != 1 {
		t.Fatal("mixed sources created approval")
	}
}
