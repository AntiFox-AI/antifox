package db

import "testing"

func TestFindingEvidenceLevelRoundTrip(t *testing.T) {
	d := openIsolatedTestDB(t)
	sp, err := d.CreateSpace("t-evidence-level", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	sd := d.ForSpace(sp.ID)
	task, err := sd.CreateTask("evidence", "evidence", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	es := sd.Exploration(task.ExplorationID)
	nodeID, err := es.AddNode(KindFinding, map[string]any{"summary": "verified"}, 1, "confirmed", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddStandaloneFinding(task.ID, nodeID, "XSS", "high", "summary", "GET / HTTP/1.1\nHTTP/1.1 200 OK", "test", nil); err != nil {
		t.Fatal(err)
	}
	if err := sd.SetFindingEvidenceLevel(nodeID, EvidenceMachineVerified); err != nil {
		t.Fatal(err)
	}
	levels, err := sd.FindingEvidenceLevels()
	if err != nil {
		t.Fatal(err)
	}
	if levels[nodeID] != EvidenceMachineVerified {
		t.Fatalf("FindingEvidenceLevels[%d]=%q", nodeID, levels[nodeID])
	}
	rows, err := sd.ListFindings(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].EvidenceLevel != EvidenceMachineVerified {
		t.Fatalf("ListFindings EvidenceLevel not selected/scanned: %+v", rows)
	}
}
