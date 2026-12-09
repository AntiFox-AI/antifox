package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const recordSelect = `id,space_id,kind,title,content,status,epistemic,context,conditions,blocked_by,remaining,attempts,next_steps,source_task_id,source_node_id,source_asset_id,revision,created_at,updated_at`

func normalizePage(n, o int) (int, int) {
	if n <= 0 {
		n = 50
	}
	if n > 200 {
		n = 200
	}
	if o < 0 {
		o = 0
	}
	return n, o
}
func scanRecord(row interface{ Scan(...any) error }) (*ResearchRecord, error) {
	var r ResearchRecord
	e := row.Scan(&r.ID, &r.SpaceID, &r.Kind, &r.Title, &r.Content, &r.Status, &r.Epistemic, &r.Context, &r.Conditions, &r.BlockedBy, &r.Remaining, &r.Attempts, &r.NextSteps, &r.SourceTaskID, &r.SourceNodeID, &r.SourceAssetID, &r.Revision, &r.CreatedAt, &r.UpdatedAt)
	if e == sql.ErrNoRows {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &r, nil
}

// conclusionKinds are the ONLY kinds a space stores going forward: what another
// task in the same space can pick up (leads, confirmed findings, half-chains) plus
// the assets/endpoints/parameters they point at. Process artifacts (fact/note/task)
// stay in the task graph; evidence stays an attachment, not a standalone record.
var conclusionKinds = map[string]bool{
	"asset": true, "endpoint": true, "parameter": true,
	"finding": true, "chain": true, "clue": true,
}

// legacyKinds are pre-tightening process mirrors. They are no longer writable via
// the API (except when editing an existing row, see validateRecord) and are hidden
// from default listings/overview so the space reads as conclusions, not a diary.
var legacyKinds = map[string]bool{"fact": true, "note": true, "task": true, "evidence": true}

func validateRecord(r *ResearchRecord) error {
	if !conclusionKinds[r.Kind] && !(r.ID > 0 && legacyKinds[r.Kind]) {
		return errors.New("invalid record kind: space records accept clue/chain/finding/asset/endpoint/parameter")
	}
	if strings.TrimSpace(r.Title) == "" {
		return errors.New("record title required")
	}
	if r.Status == "" {
		r.Status = "open"
	}
	if r.Epistemic == "" {
		r.Epistemic = "hypothesis"
	}
	if r.Epistemic != "hypothesis" && r.Epistemic != "observed" && r.Epistemic != "verified" {
		return errors.New("invalid epistemic state")
	}
	for _, p := range []*json.RawMessage{&r.Context, &r.Conditions} {
		if len(*p) == 0 {
			*p = json.RawMessage(`{}`)
		}
		if !json.Valid(*p) {
			return errors.New("invalid record JSON")
		}
	}
	for _, p := range []*json.RawMessage{&r.Attempts, &r.NextSteps} {
		if len(*p) == 0 {
			*p = json.RawMessage(`[]`)
		}
		if !json.Valid(*p) {
			return errors.New("invalid record JSON")
		}
	}
	return nil
}
func (d *DB) recordReferences(sid int64, r *ResearchRecord) error {
	for _, v := range []struct {
		id *int64
		q  string
	}{{r.SourceTaskID, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1 AND space_id=$2)`}, {r.SourceNodeID, `SELECT EXISTS(SELECT 1 FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE n.id=$1 AND e.space_id=$2)`}, {r.SourceAssetID, `SELECT EXISTS(SELECT 1 FROM assets WHERE id=$1 AND space_id=$2)`}} {
		if v.id != nil {
			var ok bool
			if e := d.QueryRow(v.q, *v.id, sid).Scan(&ok); e != nil {
				return e
			}
			if !ok {
				return ErrSpaceMismatch
			}
		}
	}
	return nil
}
func (d *DB) CreateRecord(sid int64, r *ResearchRecord) (*ResearchRecord, error) {
	r.ID = 0 // creation never inherits an id; legacy kinds are accepted on update only
	if e := validateRecord(r); e != nil {
		return nil, e
	}
	if e := d.recordReferences(sid, r); e != nil {
		return nil, e
	}
	return scanRecord(d.QueryRow(`INSERT INTO research_records(space_id,kind,title,content,status,epistemic,context,conditions,blocked_by,remaining,attempts,next_steps,source_task_id,source_node_id,source_asset_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10::jsonb,$11,$12,$13,$14,$15) RETURNING `+recordSelect, sid, r.Kind, r.Title, r.Content, r.Status, r.Epistemic, string(r.Context), string(r.Conditions), jsonOrEmpty(r.BlockedBy), jsonOrEmpty(r.Remaining), string(r.Attempts), string(r.NextSteps), r.SourceTaskID, r.SourceNodeID, r.SourceAssetID))
}
func (d *DB) GetRecord(sid, id int64) (*ResearchRecord, error) {
	return scanRecord(d.QueryRow(`SELECT `+recordSelect+` FROM research_records WHERE space_id=$1 AND id=$2`, sid, id))
}
func (d *DB) UpdateRecord(sid, id int64, r *ResearchRecord) (*ResearchRecord, error) {
	if e := validateRecord(r); e != nil {
		return nil, e
	}
	if r.Revision <= 0 {
		return nil, errors.New("revision required")
	}
	old, e := d.GetRecord(sid, id)
	if e != nil || old == nil {
		return old, e
	}
	check := *r
	for _, p := range []struct {
		n **int64
		o *int64
	}{{&check.SourceTaskID, old.SourceTaskID}, {&check.SourceNodeID, old.SourceNodeID}, {&check.SourceAssetID, old.SourceAssetID}} {
		if *p.n != nil && p.o != nil && **p.n == *p.o {
			*p.n = nil
		}
	}
	if e = d.recordReferences(sid, &check); e != nil {
		return nil, e
	}
	out, e := scanRecord(d.QueryRow(`UPDATE research_records SET manually_edited=true,kind=$3,title=$4,content=$5,status=$6,epistemic=$7,context=$8,conditions=$9,blocked_by=$10::jsonb,remaining=$11::jsonb,attempts=$12,next_steps=$13,source_task_id=$14,source_node_id=$15,source_asset_id=$16,revision=revision+1 WHERE space_id=$1 AND id=$2 AND revision=$17 RETURNING `+recordSelect, sid, id, r.Kind, r.Title, r.Content, r.Status, r.Epistemic, string(r.Context), string(r.Conditions), jsonOrEmpty(r.BlockedBy), jsonOrEmpty(r.Remaining), string(r.Attempts), string(r.NextSteps), r.SourceTaskID, r.SourceNodeID, r.SourceAssetID, r.Revision))
	if e == nil && out == nil {
		return nil, ErrRevisionConflict
	}
	return out, e
}
func (d *DB) DeleteRecord(sid, id int64) error {
	_, e := d.Exec(`DELETE FROM research_records WHERE space_id=$1 AND id=$2`, sid, id)
	return e
}
func (d *DB) ListRecords(sid int64, f RecordFilter) (Page[ResearchRecord], error) {
	f.Limit, f.Offset = normalizePage(f.Limit, f.Offset)
	p := Page[ResearchRecord]{Items: []ResearchRecord{}, Limit: f.Limit, Offset: f.Offset}
	a := []any{sid}
	w := `space_id=$1`
	if f.Kind == "" && !f.IncludeLegacy {
		w += ` AND kind NOT IN ('fact','note','task','evidence')`
	}
	for _, v := range []struct{ k, v string }{{"kind", f.Kind}, {"status", f.Status}, {"epistemic", f.Epistemic}} {
		if v.v != "" {
			a = append(a, v.v)
			w += fmt.Sprintf(" AND %s=$%d", v.k, len(a))
		}
	}
	if f.Search != "" {
		a = append(a, "%"+f.Search+"%")
		w += fmt.Sprintf(" AND (title ILIKE $%d OR content ILIKE $%d)", len(a), len(a))
	}
	if e := d.QueryRow(`SELECT count(*) FROM research_records WHERE `+w, a...).Scan(&p.Total); e != nil {
		return p, e
	}
	a = append(a, f.Limit, f.Offset)
	rs, e := d.Query(`SELECT `+recordSelect+` FROM research_records WHERE `+w+fmt.Sprintf(" ORDER BY updated_at DESC,id DESC LIMIT $%d OFFSET $%d", len(a)-1, len(a)), a...)
	if e != nil {
		return p, e
	}
	defer rs.Close()
	for rs.Next() {
		r, e := scanRecord(rs)
		if e != nil {
			return p, e
		}
		p.Items = append(p.Items, *r)
	}
	return p, rs.Err()
}

const relationSelect = `id,space_id,source_id,target_id,relation,status,description,created_at,updated_at`

func scanRelation(row interface{ Scan(...any) error }) (*Relation, error) {
	var r Relation
	e := row.Scan(&r.ID, &r.SpaceID, &r.SourceID, &r.TargetID, &r.Relation, &r.Status, &r.Description, &r.CreatedAt, &r.UpdatedAt)
	if e == sql.ErrNoRows {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &r, nil
}
func validRelation(r *Relation) error {
	if r.SourceID == r.TargetID {
		return errors.New("relation cannot self-link")
	}
	if strings.TrimSpace(r.Relation) == "" {
		return errors.New("relation name required")
	}
	if r.Status == "" {
		r.Status = "candidate"
	}
	if r.Status != "candidate" && r.Status != "confirmed" && r.Status != "rejected" {
		return errors.New("invalid relation status")
	}
	return nil
}
func (d *DB) CreateRelation(sid int64, r *Relation) (*Relation, error) {
	if e := validRelation(r); e != nil {
		return nil, e
	}
	out, e := scanRelation(d.QueryRow(`INSERT INTO research_relations(space_id,source_id,target_id,relation,status,description) SELECT $1,$2,$3,$4,$5,$6 WHERE EXISTS(SELECT 1 FROM research_records WHERE space_id=$1 AND id=$2) AND EXISTS(SELECT 1 FROM research_records WHERE space_id=$1 AND id=$3) RETURNING `+relationSelect, sid, r.SourceID, r.TargetID, r.Relation, r.Status, r.Description))
	if e == nil && out == nil {
		return nil, ErrSpaceMismatch
	}
	return out, e
}
func (d *DB) GetRelation(sid, id int64) (*Relation, error) {
	return scanRelation(d.QueryRow(`SELECT `+relationSelect+` FROM research_relations WHERE space_id=$1 AND id=$2`, sid, id))
}
func (d *DB) UpdateRelation(sid, id int64, r *Relation) (*Relation, error) {
	if e := validRelation(r); e != nil {
		return nil, e
	}
	return scanRelation(d.QueryRow(`UPDATE research_relations SET source_id=$3,target_id=$4,relation=$5,status=$6,description=$7 WHERE space_id=$1 AND id=$2 RETURNING `+relationSelect, sid, id, r.SourceID, r.TargetID, r.Relation, r.Status, r.Description))
}
func (d *DB) DeleteRelation(sid, id int64) error {
	_, e := d.Exec(`DELETE FROM research_relations WHERE space_id=$1 AND id=$2`, sid, id)
	return e
}

// ListRelations returns relation edges. By default it hides edges touching legacy
// process records (fact/note/task/evidence): those edges belonged to the old
// task-graph mirror, not to the space's conclusion layer. Pass true to include them.
func (d *DB) ListRelations(sid int64, status string, limit, offset int, includeLegacy ...bool) (Page[Relation], error) {
	limit, offset = normalizePage(limit, offset)
	p := Page[Relation]{Items: []Relation{}, Limit: limit, Offset: offset}
	a := []any{sid}
	w := `space_id=$1`
	if len(includeLegacy) == 0 || !includeLegacy[0] {
		w += ` AND EXISTS(SELECT 1 FROM research_records s WHERE s.id=research_relations.source_id AND s.kind NOT IN ('fact','note','task','evidence'))` +
			` AND EXISTS(SELECT 1 FROM research_records t WHERE t.id=research_relations.target_id AND t.kind NOT IN ('fact','note','task','evidence'))`
	}
	if status != "" {
		a = append(a, status)
		w += fmt.Sprintf(" AND status=$%d", len(a))
	}
	if e := d.QueryRow(`SELECT count(*) FROM research_relations WHERE `+w, a...).Scan(&p.Total); e != nil {
		return p, e
	}
	a = append(a, limit, offset)
	rs, e := d.Query(`SELECT `+relationSelect+` FROM research_relations WHERE `+w+fmt.Sprintf(" ORDER BY updated_at DESC,id DESC LIMIT $%d OFFSET $%d", len(a)-1, len(a)), a...)
	if e != nil {
		return p, e
	}
	defer rs.Close()
	for rs.Next() {
		r, e := scanRelation(rs)
		if e != nil {
			return p, e
		}
		p.Items = append(p.Items, *r)
	}
	return p, rs.Err()
}
func (d *DB) SpaceOverview(id int64) (*SpaceOverview, error) {
	s, e := d.GetSpace(id)
	if e != nil || s == nil {
		return nil, e
	}
	o := &SpaceOverview{Space: s, Counts: map[string]int{}, RecordsByKind: map[string]int{}, RecordsByStatus: map[string]int{}, TasksByStatus: map[string]int{}, OpenChains: []ResearchRecord{}, Candidates: []Relation{}, RecentRecords: []ResearchRecord{}, Tasks: []SpaceTaskSummary{}, Findings: []SpaceFindingSummary{}, Assets: []SpaceAssetSummary{}, FindingsBySeverity: map[string]int{}, AssetsByType: map[string]int{}}
	for _, v := range []struct {
		q   string
		dst map[string]int
	}{{`SELECT kind,count(*) FROM research_records WHERE space_id=$1 AND kind NOT IN ('fact','note','task','evidence') GROUP BY kind`, o.RecordsByKind}, {`SELECT status,count(*) FROM research_records WHERE space_id=$1 AND kind NOT IN ('fact','note','task','evidence') GROUP BY status`, o.RecordsByStatus}, {`SELECT status,count(*) FROM tasks WHERE space_id=$1 AND deleted_at IS NULL GROUP BY status`, o.TasksByStatus}, {`SELECT COALESCE(NULLIF(severity,''),'unknown'),count(*) FROM findings WHERE space_id=$1 GROUP BY 1`, o.FindingsBySeverity}, {`SELECT type,count(*) FROM assets WHERE space_id=$1 GROUP BY type`, o.AssetsByType}} {
		rs, e := d.Query(v.q, id)
		if e != nil {
			return nil, e
		}
		for rs.Next() {
			var k string
			var n int
			if e = rs.Scan(&k, &n); e != nil {
				rs.Close()
				return nil, e
			}
			v.dst[k] = n
		}
		e = rs.Err()
		rs.Close()
		if e != nil {
			return nil, e
		}
	}
	// Relation counts only cover edges between live conclusions; legacy process edges
	// are preserved but not reported (they belong to the old task-graph mirror).
	liveRel := `EXISTS(SELECT 1 FROM research_records a WHERE a.id=research_relations.source_id AND a.kind NOT IN ('fact','note','task','evidence')) AND EXISTS(SELECT 1 FROM research_records b WHERE b.id=research_relations.target_id AND b.kind NOT IN ('fact','note','task','evidence'))`
	for _, v := range []struct{ k, q string }{{"records", `SELECT count(*) FROM research_records WHERE space_id=$1 AND kind NOT IN ('fact','note','task','evidence')`}, {"assets", `SELECT count(*) FROM assets WHERE space_id=$1`}, {"tasks", `SELECT count(*) FROM tasks WHERE space_id=$1 AND deleted_at IS NULL`}, {"relations", `SELECT count(*) FROM research_relations WHERE space_id=$1 AND ` + liveRel}, {"confirmed_relations", `SELECT count(*) FROM research_relations WHERE space_id=$1 AND status='confirmed' AND ` + liveRel}, {"candidate_relations", `SELECT count(*) FROM research_relations WHERE space_id=$1 AND status='candidate' AND ` + liveRel}, {"findings", `SELECT count(*) FROM findings WHERE space_id=$1`}} {
		var n int
		if e = d.QueryRow(v.q, id).Scan(&n); e != nil {
			return nil, e
		}
		o.Counts[v.k] = n
	}
	for k, n := range o.RecordsByKind {
		o.Counts[k] = n
	}
	rp, e := d.ListRecords(id, RecordFilter{Limit: 20})
	if e != nil {
		return nil, e
	}
	o.RecentRecords = rp.Items
	// 同空间共享信息：任务、发现、资产全部按 space_id 聚合，跨任务可见。
	if e = d.collectSpaceTasks(id, o); e != nil {
		return nil, e
	}
	if e = d.collectSpaceFindings(id, o); e != nil {
		return nil, e
	}
	if e = d.collectSpaceAssets(id, o); e != nil {
		return nil, e
	}
	rels, e := d.ListRelations(id, "candidate", 20, 0)
	if e != nil {
		return nil, e
	}
	o.Candidates = rels.Items
	rs, e := d.Query(`SELECT `+recordSelect+` FROM research_records WHERE space_id=$1 AND kind='chain' AND status NOT IN ('done','closed','rejected','verified') ORDER BY updated_at DESC,id DESC LIMIT 20`, id)
	if e != nil {
		return nil, e
	}
	defer rs.Close()
	for rs.Next() {
		r, e := scanRecord(rs)
		if e != nil {
			return nil, e
		}
		o.OpenChains = append(o.OpenChains, *r)
	}
	return o, rs.Err()
}

// collectSpaceTasks 汇总空间内任务（跨任务共享视图的入口）。
func (d *DB) collectSpaceTasks(spaceID int64, o *SpaceOverview) error {
	rs, e := d.Query(`SELECT id::text, name, status, description, to_char(created_at,'YYYY-MM-DD"T"HH24:MI:SSOF') FROM tasks WHERE space_id=$1 AND deleted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 50`, spaceID)
	if e != nil {
		return e
	}
	defer rs.Close()
	for rs.Next() {
		var t SpaceTaskSummary
		if e = rs.Scan(&t.ID, &t.Name, &t.Status, &t.Description, &t.CreatedAt); e != nil {
			return e
		}
		o.Tasks = append(o.Tasks, t)
	}
	return rs.Err()
}

// collectSpaceFindings 汇总空间内发现（含已删除任务的遗留发现，按空间归属而非任务归属）。
func (d *DB) collectSpaceFindings(spaceID int64, o *SpaceOverview) error {
	rs, e := d.Query(`SELECT id, COALESCE(task_id::text,''), vulnclass, severity, summary, to_char(created_at,'YYYY-MM-DD"T"HH24:MI:SSOF') FROM findings WHERE space_id=$1 ORDER BY created_at DESC, id DESC LIMIT 50`, spaceID)
	if e != nil {
		return e
	}
	defer rs.Close()
	for rs.Next() {
		var f SpaceFindingSummary
		if e = rs.Scan(&f.ID, &f.TaskID, &f.Vulnclass, &f.Severity, &f.Summary, &f.CreatedAt); e != nil {
			return e
		}
		o.Findings = append(o.Findings, f)
	}
	return rs.Err()
}

// collectSpaceAssets 汇总空间内资产，按最近更新时间取前 50 条。
func (d *DB) collectSpaceAssets(spaceID int64, o *SpaceOverview) error {
	rs, e := d.Query(`SELECT id, type, COALESCE(url,domain,ip,app_name,''), COALESCE(url,''), COALESCE(domain,''), COALESCE(ip,''), COALESCE(array_to_string(task_ids,','),''), to_char(created_at,'YYYY-MM-DD"T"HH24:MI:SSOF') FROM assets WHERE space_id=$1 ORDER BY updated_at DESC, id DESC LIMIT 50`, spaceID)
	if e != nil {
		return e
	}
	defer rs.Close()
	for rs.Next() {
		var a SpaceAssetSummary
		var taskIDs string
		if e = rs.Scan(&a.ID, &a.Type, &a.Title, &a.URL, &a.Domain, &a.IP, &taskIDs, &a.CreatedAt); e != nil {
			return e
		}
		a.TaskIDs = []int64{}
		for _, part := range strings.Split(taskIDs, ",") {
			if n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
				a.TaskIDs = append(a.TaskIDs, n)
			}
		}
		o.Assets = append(o.Assets, a)
	}
	return rs.Err()
}

// jsonOrEmpty 把可能为 nil 的 jsonb 列写成合法空数组，避免 NULL 进 NOT NULL 列。
func jsonOrEmpty(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return "[]"
	}
	return string(raw)
}
