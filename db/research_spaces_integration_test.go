package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// researchSpacesFixture owns an isolated PostgreSQL schema and never accesses
// report files. beforeMigration may seed rows in the historical schema.
func researchSpacesFixture(t *testing.T, beforeMigration func(*DB)) *DB {
	t.Helper()
	conn, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		t.Skipf("postgres unavailable: %v", err)
	}
	d := &DB{DB: conn}
	name := fmt.Sprintf("research_spaces_test_%d", time.Now().UnixNano())
	if _, err := d.Exec(`CREATE SCHEMA "` + name + `"`); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// name is constructed above solely from a fixed prefix and an integer.
		if _, err := d.Exec(`DROP SCHEMA "` + name + `" CASCADE`); err != nil {
			t.Error(err)
		}
		d.Close()
	})
	if _, err := d.Exec(`SET search_path TO "` + name + `"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if beforeMigration != nil {
		beforeMigration(d)
	}
	if err := d.InitSpaceSchema(); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatal(err)
	}
	legacy, err := d.GetSpace(1)
	if err != nil || legacy == nil {
		t.Fatalf("legacy migration space: %+v %v", legacy, err)
	}
	return d
}

func researchMustRecord(t *testing.T, d *DB, sid int64, r ResearchRecord) *ResearchRecord {
	t.Helper()
	out, err := d.CreateRecord(sid, &r)
	if err != nil || out == nil {
		t.Fatalf("create record: %+v %v", out, err)
	}
	return out
}

func researchMirror(t *testing.T, d *DB, sid int64, key string) *ResearchRecord {
	t.Helper()
	r, err := scanRecord(d.QueryRow(`SELECT `+recordSelect+` FROM research_records WHERE space_id=$1 AND mirror_key=$2`, sid, key))
	if err != nil || r == nil {
		t.Fatalf("mirror %q: %+v %v", key, r, err)
	}
	return r
}

func TestResearchSpacesMigrationRestart(t *testing.T) {
	var nodeID, assetID int64
	d := researchSpacesFixture(t, func(d *DB) {
		var expID, taskID int64
		if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('legacy') RETURNING id`).Scan(&expID); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`INSERT INTO tasks(description,goal,exploration_id) VALUES ('legacy','legacy',$1) RETURNING id`, expID).Scan(&taskID); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`INSERT INTO exploration_nodes(exploration_id,kind,state,payload) VALUES ($1,'finding','confirmed','{"summary":"legacy finding"}') RETURNING id`, expID).Scan(&nodeID); err != nil {
			t.Fatal(err)
		}
		if err := d.QueryRow(`INSERT INTO assets(type,domain,task_ids) VALUES ('root_domain','legacy.example',ARRAY[$1::bigint]) RETURNING id`, taskID).Scan(&assetID); err != nil {
			t.Fatal(err)
		}
	})
	finding := researchMirror(t, d, 1, fmt.Sprintf("node:%d", nodeID))
	asset := researchMirror(t, d, 1, fmt.Sprintf("asset:%d", assetID))
	if finding.Epistemic != "hypothesis" || asset.Epistemic != "observed" || finding.SourceTaskID == nil || asset.SourceTaskID == nil {
		t.Fatalf("legacy output backfill: %+v %+v", finding, asset)
	}
	var before, after int
	if err := d.QueryRow(`SELECT count(*) FROM research_records`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := d.Exec(schemaSQL); err != nil {
			t.Fatal(err)
		}
		if err := d.InitSpaceSchema(); err != nil {
			t.Fatal(err)
		}
		if err := d.InitAssetSpacesSchema(); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.QueryRow(`SELECT count(*) FROM research_records`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after || after != 2 {
		t.Fatalf("restart duplicated output mirrors: before=%d after=%d", before, after)
	}
	s, err := d.CreateSpace("  new research  ", "goal", "description")
	if err != nil || s == nil || s.ID != 2 || s.Name != "new research" {
		t.Fatalf("new space after reserved legacy ID: %+v %v", s, err)
	}
	updated, err := d.UpdateSpace(s.ID, "renamed", "updated goal", "updated description")
	if err != nil || updated == nil || updated.Goal != "updated goal" || updated.Name != "renamed" {
		t.Fatalf("space update: %+v %v", updated, err)
	}
	listed, err := d.ListSpaces()
	if err != nil || len(listed) != 2 {
		t.Fatalf("space list: %d %v", len(listed), err)
	}
	if _, err := d.CreateSpace(" ", "", ""); err == nil {
		t.Fatal("empty space name accepted")
	}
	if _, err := d.DeleteSpace(s.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := d.GetSpace(s.ID); err != nil || got != nil {
		t.Fatalf("space delete: %+v %v", got, err)
	}
	if _, err := d.DeleteSpace(1); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if err := d.InitSpaceSchema(); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatal(err)
	}
	if legacy, err := d.GetSpace(1); err != nil || legacy != nil {
		t.Fatalf("deleted legacy space recreated on restart: %+v %v", legacy, err)
	}
}

func TestResearchSpacesRecordsRelationsRevisions(t *testing.T) {
	d := researchSpacesFixture(t, nil)
	s, err := d.CreateSpace("other", "goal", "")
	if err != nil {
		t.Fatal(err)
	}
	a := researchMustRecord(t, d, 1, ResearchRecord{Kind: "clue", Title: "legacy clue", Content: "a"})
	if _, err := d.CreateRecord(1, &ResearchRecord{ID: 99, Kind: "note", Title: "id bypass"}); err == nil {
		t.Fatal("creation accepted a legacy process kind through a supplied id")
	}
	b := researchMustRecord(t, d, s.ID, ResearchRecord{Kind: "chain", Title: "candidate chain", Content: "version one", Context: json.RawMessage(`{"scope":"own"}`), Conditions: json.RawMessage(`{"login":true}`), Attempts: json.RawMessage(`[{"result":"partial"}]`), NextSteps: json.RawMessage(`["verify"]`)})
	c := researchMustRecord(t, d, s.ID, ResearchRecord{Kind: "endpoint", Title: "endpoint", Epistemic: "observed"})
	if b.Revision != 1 || b.Epistemic != "hypothesis" || b.Status != "open" {
		t.Fatalf("record defaults: %+v", b)
	}
	if got, err := d.GetRecord(1, b.ID); err != nil || got != nil {
		t.Fatalf("cross-space record read: %+v %v", got, err)
	}
	page, err := d.ListRecords(s.ID, RecordFilter{Kind: "chain", Search: "candidate", Limit: 1})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != b.ID {
		t.Fatalf("record filters: %+v %v", page, err)
	}
	stale := *b
	change := *b
	change.Content = "version two"
	change.Epistemic = "verified"
	b, err = d.UpdateRecord(s.ID, b.ID, &change)
	if err != nil || b == nil || b.Revision != 2 {
		t.Fatalf("record revision update: %+v %v", b, err)
	}
	if _, err := d.UpdateRecord(s.ID, b.ID, &stale); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale revision accepted: %v", err)
	}
	var snapshot string
	var histories int
	if err := d.QueryRow(`SELECT snapshot->>'content' FROM research_record_revisions WHERE record_id=$1 AND revision=1`, b.ID).Scan(&snapshot); err != nil || snapshot != "version one" {
		t.Fatalf("revision snapshot: %q %v", snapshot, err)
	}
	if _, err := d.Exec(`UPDATE research_records SET content='version three' WHERE id=$1`, b.ID); err != nil {
		t.Fatal(err)
	}
	b, err = d.GetRecord(s.ID, b.ID)
	if err != nil || b.Revision != 3 {
		t.Fatalf("direct SQL history revision: %+v %v", b, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM research_record_revisions WHERE record_id=$1`, b.ID).Scan(&histories); err != nil || histories != 2 {
		t.Fatalf("revision history count: %d %v", histories, err)
	}
	if got, err := d.UpdateRecord(1, b.ID, b); err != nil || got != nil {
		t.Fatalf("cross-space update: %+v %v", got, err)
	}
	if err := d.DeleteRecord(1, b.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := d.GetRecord(s.ID, b.ID); err != nil || got == nil {
		t.Fatalf("cross delete damaged record: %+v %v", got, err)
	}
	rel, err := d.CreateRelation(s.ID, &Relation{SourceID: b.ID, TargetID: c.ID, Relation: "supports"})
	if err != nil || rel == nil || rel.Status != "candidate" {
		t.Fatalf("same-space relation: %+v %v", rel, err)
	}
	if _, err := d.CreateRelation(s.ID, &Relation{SourceID: b.ID, TargetID: a.ID, Relation: "cross"}); !errors.Is(err, ErrSpaceMismatch) {
		t.Fatalf("API cross relation: %v", err)
	}
	for _, ids := range [][2]int64{{a.ID, c.ID}, {b.ID, a.ID}} {
		if _, err := d.Exec(`INSERT INTO research_relations(space_id,source_id,target_id,relation) VALUES ($1,$2,$3,'raw cross')`, s.ID, ids[0], ids[1]); err == nil {
			t.Fatal("SQL composite FK accepted cross-space relation")
		}
	}
	if _, err := d.Exec(`UPDATE research_relations SET target_id=$2 WHERE id=$1`, rel.ID, a.ID); err == nil {
		t.Fatal("SQL relation update escaped composite FK")
	}
	if got, err := d.GetRelation(1, rel.ID); err != nil || got != nil {
		t.Fatalf("cross relation read: %+v %v", got, err)
	}
	rel.Status = "confirmed"
	rel.Description = "validated relationship"
	rel, err = d.UpdateRelation(s.ID, rel.ID, rel)
	if err != nil || rel == nil || rel.Status != "confirmed" {
		t.Fatalf("relation update: %+v %v", rel, err)
	}
	rels, err := d.ListRelations(s.ID, "confirmed", 20, 0)
	if err != nil || rels.Total != 1 || len(rels.Items) != 1 {
		t.Fatalf("relation list: %+v %v", rels, err)
	}
	overview, err := d.SpaceOverview(s.ID)
	if err != nil || overview.Counts["records"] != 2 || overview.Counts["confirmed_relations"] != 1 || len(overview.OpenChains) != 1 {
		t.Fatalf("space overview: %+v %v", overview, err)
	}
	if err := d.DeleteRecord(s.ID, c.ID); err != nil {
		t.Fatal(err)
	}
	if rel, err := d.GetRelation(s.ID, rel.ID); err != nil || rel != nil {
		t.Fatalf("record relation cascade: %+v %v", rel, err)
	}
}

func TestResearchSpacesReferencesMirrorsAndTaskRetention(t *testing.T) {
	d := researchSpacesFixture(t, nil)
	s, err := d.CreateSpace("outputs", "", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.ForSpace(1).CreateTask("legacy", "description", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	own := d.ForSpace(s.ID)
	task, err := own.CreateTask("own", "description", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	exp := own.Exploration(task.ExplorationID)
	nodeID, err := exp.AddNode("finding", map[string]any{"summary": "captured finding", "version": 1}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	assetID, err := own.Assets().UpsertRootDomain(UpsertRootDomainReq{Domain: "output.example", TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	r := researchMustRecord(t, d, s.ID, ResearchRecord{Kind: "clue", Title: "same-space references", SourceTaskID: &task.ID, SourceNodeID: &nodeID, SourceAssetID: &assetID})
	foreignAsset, err := d.AssetsForSpace(1).UpsertRootDomain(UpsertRootDomainReq{Domain: "output.example", TaskID: other.ID})
	if err != nil {
		t.Fatal(err)
	}
	foreignNode, err := d.ForSpace(1).Exploration(other.ExplorationID).OriginFactID()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []ResearchRecord{{Kind: "clue", Title: "cross task", SourceTaskID: &other.ID}, {Kind: "clue", Title: "cross node", SourceNodeID: &foreignNode}, {Kind: "clue", Title: "cross asset", SourceAssetID: &foreignAsset}} {
		if _, err := d.CreateRecord(s.ID, &bad); !errors.Is(err, ErrSpaceMismatch) {
			t.Fatalf("foreign record source accepted: %+v %v", bad, err)
		}
	}
	mirror := researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", nodeID))
	if mirror.Kind != "finding" || mirror.Epistemic != "hypothesis" || mirror.Status != "confirmed" || mirror.SourceTaskID == nil || *mirror.SourceTaskID != task.ID {
		t.Fatalf("node output capture: %+v", mirror)
	}
	assetMirror := researchMirror(t, d, s.ID, fmt.Sprintf("asset:%d", assetID))
	if assetMirror.Kind != "asset" || assetMirror.Epistemic != "observed" || assetMirror.SourceAssetID == nil || *assetMirror.SourceAssetID != assetID {
		t.Fatalf("asset output capture: %+v", assetMirror)
	}
	activityID, err := exp.AppendActivity(Activity{NodeID: &nodeID, Kind: "result", IsError: true, Summary: "attempt blocked", Detail: "fixture result"})
	if err != nil {
		t.Fatal(err)
	}
	// Task activity is process, not a conclusion: it must not spawn a space record.
	var activityRecords int
	if err := d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND mirror_key=$2`, s.ID, fmt.Sprintf("activity:%d", activityID)).Scan(&activityRecords); err != nil || activityRecords != 0 {
		t.Fatalf("activity output should stay in the task graph, got %d records: %v", activityRecords, err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET payload='{"summary":"version two","version":2}' WHERE id=$1`, nodeID); err != nil {
		t.Fatal(err)
	}
	mirror = researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", nodeID))
	if !strings.Contains(mirror.Content, `"version": 2`) {
		t.Fatalf("first automatic output update missing: %+v", mirror)
	}
	// A human edit must survive later model/source updates.
	edit := *mirror
	edit.Content = "human interpretation"
	edit.Epistemic = "verified"
	mirror, err = d.UpdateRecord(s.ID, mirror.ID, &edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE exploration_nodes SET payload='{"summary":"version three","version":3}' WHERE id=$1`, nodeID); err != nil {
		t.Fatal(err)
	}
	mirror = researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", nodeID))
	if mirror.Content != "human interpretation" || mirror.Epistemic != "verified" || !strings.Contains(string(mirror.Context), `"version": 3`) {
		t.Fatalf("source update overwrote human interpretation or lost latest source: %+v", mirror)
	}
	if err := own.DeleteTask(task.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{r.ID, mirror.ID, assetMirror.ID} {
		got, err := d.GetRecord(s.ID, id)
		if err != nil || got == nil || got.SourceTaskID == nil || *got.SourceTaskID != task.ID {
			t.Fatalf("output did not outlive task: %+v %v", got, err)
		}
	}
	persisted, err := d.GetRecord(s.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	persisted.Content = "editable after task removal"
	if _, err := d.UpdateRecord(s.ID, persisted.ID, persisted); err != nil {
		t.Fatalf("unchanged numeric provenance blocked post-task editing: %v", err)
	}
}

func TestResearchSpacesDeleteIsolation(t *testing.T) {
	d := researchSpacesFixture(t, nil)
	s, err := d.CreateSpace("delete me", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var doomedTask int64
	for _, sid := range []int64{1, s.ID} {
		own := d.ForSpace(sid)
		task, err := own.CreateTask("task", "description", "goal", "", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if sid == s.ID {
			doomedTask = task.ID
		}
		company, _, err := own.Companies().UpsertCompany("company", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, _, errs := own.Companies().AddScope(company, []string{"delete.example"}, ""); len(errs) != 0 {
			t.Fatal(errs)
		}
		asset, err := own.Assets().UpsertRootDomain(UpsertRootDomainReq{Domain: "delete.example", TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		node, err := own.Exploration(task.ExplorationID).AddNode("finding", map[string]any{"summary": "finding"}, 0, "confirmed", "worker", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := own.AddFinding(task.ID, node, "class", "high", "summary", "evidence", "worker", []int64{asset}); err != nil {
			t.Fatal(err)
		}
		if _, err := own.AddKnowledgeDoc(&KnowledgeDoc{Title: "knowledge", Content: "content"}); err != nil {
			t.Fatal(err)
		}
		if _, err := own.CreateConversation("auto", "conversation", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := own.AddReport(task.ID, "task", "fixture.docx", fmt.Sprintf("fixture-space-%d.docx", sid), 1, ""); err != nil {
			t.Fatal(err)
		}
		x := researchMustRecord(t, d, sid, ResearchRecord{Kind: "clue", Title: "retained clue"})
		y := researchMustRecord(t, d, sid, ResearchRecord{Kind: "chain", Title: "retained chain"})
		if _, err := d.CreateRelation(sid, &Relation{SourceID: x.ID, TargetID: y.ID, Relation: "supports"}); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(sid int64) map[string]int {
		t.Helper()
		out := map[string]int{}
		for _, table := range []string{"tasks", "explorations", "companies", "company_scope", "assets", "findings", "conversations", "knowledge_docs", "reports", "research_records", "research_relations"} {
			var n int
			if err := d.QueryRow(`SELECT count(*) FROM `+table+` WHERE space_id=$1`, sid).Scan(&n); err != nil {
				t.Fatal(err)
			}
			out[table] = n
		}
		return out
	}
	before := counts(1)
	deleted, err := d.DeleteSpace(s.ID)
	if err != nil || deleted == nil {
		t.Fatalf("delete space: %+v %v", deleted, err)
	}
	if !reflect.DeepEqual(deleted.TaskIDs, []int64{doomedTask}) || !reflect.DeepEqual(deleted.Files, []string{fmt.Sprintf("fixture-space-%d.docx", s.ID)}) {
		t.Fatalf("deletion returned wrong task/report paths: %+v", deleted)
	}
	if after := counts(1); !reflect.DeepEqual(before, after) {
		t.Fatalf("other space damaged: before=%v after=%v", before, after)
	}
	for table, n := range counts(s.ID) {
		if n != 0 {
			t.Fatalf("deleted space left %d rows in %s", n, table)
		}
	}
	if got, err := d.GetSpace(s.ID); err != nil || got != nil {
		t.Fatalf("deleted space still exists: %+v %v", got, err)
	}
	if again, err := d.DeleteSpace(s.ID); err != nil || again != nil {
		t.Fatalf("idempotent space delete: %+v %v", again, err)
	}
}

func TestResearchSpacesParameterEvidenceEdgeProvenance(t *testing.T) {
	d := researchSpacesFixture(t, nil)
	s, err := d.CreateSpace("mirrored outputs", "", "")
	if err != nil {
		t.Fatal(err)
	}
	own := d.ForSpace(s.ID)
	task, err := own.CreateTask("source task", "description", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	exp := own.Exploration(task.ExplorationID)
	origin, err := exp.OriginFactID()
	if err != nil {
		t.Fatal(err)
	}
	// The task root fact is process material: it must not become a space record.
	var originRecords int
	if err := d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND mirror_key=$2`, s.ID, fmt.Sprintf("node:%d", origin)).Scan(&originRecords); err != nil || originRecords != 0 {
		t.Fatalf("origin fact should stay in the task graph, got %d records: %v", originRecords, err)
	}
	lead, err := exp.AddNode("hint", map[string]any{"summary": "suspected idor"}, 0, "active", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	finding, err := exp.AddNode("finding", map[string]any{"summary": "observed response", "confidence": "observed"}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO exploration_edges(exploration_id,src_id,dst_id,rel) VALUES ($1,$2,$3,'proves')`, task.ExplorationID, lead, finding); err != nil {
		t.Fatal(err)
	}
	leadRecord := researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", lead))
	if leadRecord.Kind != "clue" {
		t.Fatalf("hint should mirror as clue: %+v", leadRecord)
	}
	findingRecord := researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", finding))
	var edgeCount int
	if err := d.QueryRow(`SELECT count(*) FROM research_relations WHERE space_id=$1 AND source_id=$2 AND target_id=$3 AND relation='proves' AND status='candidate'`, s.ID, leadRecord.ID, findingRecord.ID).Scan(&edgeCount); err != nil || edgeCount != 1 {
		t.Fatalf("exploration edge candidate mirror count=%d: %v", edgeCount, err)
	}

	endpointID, err := own.Assets().UpsertEndpoint(UpsertEndpointReq{URL: "https://api.mirror.example/v1/items", Method: "POST", TaskID: task.ID, Params: []map[string]any{{"name": "account_id", "location": "body", "type": "integer", "required": true}}})
	if err != nil {
		t.Fatal(err)
	}
	var parameterKey string
	if err := d.QueryRow(`SELECT mirror_key FROM research_records WHERE space_id=$1 AND kind='parameter' AND source_asset_id=$2`, s.ID, endpointID).Scan(&parameterKey); err != nil {
		t.Fatal(err)
	}
	parameter := researchMirror(t, d, s.ID, parameterKey)
	if parameter.Epistemic != "observed" || !strings.Contains(parameter.Content, "account_id") || !strings.Contains(string(parameter.Context), "body") || parameter.SourceTaskID == nil || *parameter.SourceTaskID != task.ID {
		t.Fatalf("endpoint parameter mirror: %+v", parameter)
	}

	if _, err := d.Exec(`INSERT INTO finding_evidence(node_id,filename,caption,step_index,sort_order) VALUES ($1,'evidence.png','response screenshot',2,1)`, finding); err != nil {
		t.Fatal(err)
	}
	var evidenceKey string
	if err := d.QueryRow(`SELECT mirror_key FROM research_records WHERE space_id=$1 AND kind='evidence' AND source_node_id=$2`, s.ID, finding).Scan(&evidenceKey); err != nil {
		t.Fatal(err)
	}
	evidence := researchMirror(t, d, s.ID, evidenceKey)
	if evidence.Epistemic != "observed" || evidence.Title != "response screenshot" || evidence.SourceNodeID == nil || *evidence.SourceNodeID != finding || evidence.SourceTaskID == nil || *evidence.SourceTaskID != task.ID {
		t.Fatalf("finding evidence mirror: %+v", evidence)
	}
	var sourceExplorationID int64
	if err := d.QueryRow(`SELECT source_exploration_id FROM research_records WHERE id=$1`, evidence.ID).Scan(&sourceExplorationID); err != nil || sourceExplorationID != task.ExplorationID {
		t.Fatalf("source exploration before task delete: %d %v", sourceExplorationID, err)
	}

	if err := own.DeleteTask(task.ID); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		id                  int64
		requiresExploration bool
	}{
		{leadRecord.ID, true},
		{findingRecord.ID, true},
		{parameter.ID, false},
		{evidence.ID, true},
	} {
		var gotSpace int64
		var gotExploration sql.NullInt64
		if err := d.QueryRow(`SELECT space_id,source_exploration_id FROM research_records WHERE id=$1`, item.id).Scan(&gotSpace, &gotExploration); err != nil {
			t.Fatalf("mirrored record %d deleted with task: %v", item.id, err)
		}
		if gotSpace != s.ID || (item.requiresExploration && (!gotExploration.Valid || gotExploration.Int64 != task.ExplorationID)) {
			t.Fatalf("mirrored record %d lost space/exploration provenance: space=%d exploration=%+v", item.id, gotSpace, gotExploration)
		}
		if record, err := d.GetRecord(s.ID, item.id); err != nil || record == nil {
			t.Fatalf("record %d unavailable after task deletion: %+v %v", item.id, record, err)
		}
	}
	var remainingEdges, remainingEvidence, remainingAssets int
	if err := d.QueryRow(`SELECT count(*) FROM exploration_edges WHERE exploration_id=$1`, task.ExplorationID).Scan(&remainingEdges); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM finding_evidence WHERE node_id=$1`, finding).Scan(&remainingEvidence); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE id=$1 AND space_id=$2`, endpointID, s.ID).Scan(&remainingAssets); err != nil {
		t.Fatal(err)
	}
	if remainingEdges != 0 || remainingEvidence != 1 || remainingAssets != 1 {
		t.Fatalf("task deletion source artifact retention: edges=%d evidence=%d assets=%d; want graph edges cascaded and independent evidence/assets retained", remainingEdges, remainingEvidence, remainingAssets)
	}
}

func TestResearchSpacesAutomaticMirrorFreshness(t *testing.T) {
	d := researchSpacesFixture(t, nil)
	s, err := d.CreateSpace("automatic outputs", "", "")
	if err != nil {
		t.Fatal(err)
	}
	own := d.ForSpace(s.ID)
	task, err := own.CreateTask("task", "description", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := own.Exploration(task.ExplorationID).OriginFactID()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("new_task_origin_not_mirrored", func(t *testing.T) {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND mirror_key=$2`, s.ID, fmt.Sprintf("node:%d", origin)).Scan(&n); err != nil || n != 0 {
			t.Fatalf("origin fact should stay in the task graph, got %d records: %v", n, err)
		}
	})
	node, err := own.Exploration(task.ExplorationID).AddNode("finding", map[string]any{"summary": "automatic one", "version": 1}, 0, "confirmed", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("repeated_automatic_output_updates", func(t *testing.T) {
		for version := 2; version <= 3; version++ {
			payload := fmt.Sprintf(`{"summary":"automatic update","version":%d}`, version)
			if _, err := d.Exec(`UPDATE exploration_nodes SET payload=$2::jsonb WHERE id=$1`, node, payload); err != nil {
				t.Fatal(err)
			}
			mirror := researchMirror(t, d, s.ID, fmt.Sprintf("node:%d", node))
			var content map[string]any
			if err := json.Unmarshal([]byte(mirror.Content), &content); err != nil {
				t.Fatal(err)
			}
			if content["version"] != float64(version) {
				t.Fatalf("automatic source version %d froze at revision %d: %s", version, mirror.Revision, mirror.Content)
			}
		}
	})
}
