package db

import (
	"fmt"
	"strings"
)

// Attempt 是一次「试过但没成」的尝试（失败/被拦/否证/部分成功）。
//
// 为什么要单独落一张表，而不是复用 facts：
// facts 是不可变的知识结论，按时序线性堆积，planner 每轮要从几十上百条事实里自己
// 归纳"哪些方向已经试死了"——实测效果很差（同类方向被反复重派：
// "重跑被中断的 #1667"、"收口 1783 遗留欠账"）。attempts 按 host×technique 可聚合，
// 每轮只需注入一行摘要，就能让规划者避开已死的方向。
type Attempt struct {
	ID             int64  `json:"id"`
	SpaceID        int64  `json:"space_id"`
	ExplorationID  int64  `json:"exploration_id,omitempty"`
	IntentID       int64  `json:"intent_id,omitempty"`
	Host           string `json:"host"`
	Technique      string `json:"technique"`
	Target         string `json:"target,omitempty"`
	Outcome        string `json:"outcome"` // failed | blocked | negative | partial
	Note           string `json:"note,omitempty"`
	Evidence       string `json:"evidence,omitempty"`
	EvidenceNodeID int64  `json:"evidence_node_id,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
}

var validAttemptOutcome = map[string]bool{
	"failed": true, "blocked": true, "negative": true, "partial": true,
}

// AttemptDigestRow 是「按 host×technique 聚合后的一行」，用于每轮注入。
type AttemptDigestRow struct {
	Host      string `json:"host"`
	Technique string `json:"technique"`
	Outcome   string `json:"outcome"` // 取最近一次的结论
	Times     int    `json:"times"`   // 同一组合被尝试过几次（次数越多越像死路）
	Note      string `json:"note,omitempty"`
	LastAt    string `json:"last_at,omitempty"`
}

const attemptCols = `id, space_id, COALESCE(exploration_id,0), COALESCE(intent_id,0), host, technique,
       target, outcome, note, evidence, COALESCE(evidence_node_id,0), created_at::text`

// RecordAttempts 批量写入尝试记录。空 host+technique 的组合会被丢弃（无检索价值）。
func (s *ExplorationStore) RecordAttempts(items []Attempt) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	// intent_id 必须是本任务、本空间下真实存在的意图节点。
	// 历史上出过 worker 拿别的空间节点 id 直接写入的事故；attempts 的 intent_id 虽是弱引用，
	// 但脏 id 会让"哪条意图产生的失败"永久错位，所以在这里就拒绝，而不是等到排查时才发现。
	if ids := distinctPositiveIntents(items); len(ids) > 0 {
		rows, err := s.db.Query(`SELECT id FROM exploration_nodes
			WHERE id = ANY($1) AND exploration_id=$2 AND kind='intent'
			  AND EXISTS (SELECT 1 FROM explorations e WHERE e.id=$2 AND e.space_id=$3)`,
			ids, s.expID, s.SpaceID())
		if err != nil {
			return 0, err
		}
		found := map[int64]bool{}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			found[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return 0, err
		}
		for _, id := range ids {
			if !found[id] {
				return 0, fmt.Errorf("intent_id %d 不属于当前任务/空间，拒绝记录该尝试", id)
			}
		}
	}

	n := 0
	for _, a := range items {
		host := strings.TrimSpace(a.Host)
		tech := strings.TrimSpace(a.Technique)
		if host == "" && tech == "" {
			continue
		}
		outcome := strings.TrimSpace(a.Outcome)
		if outcome == "" {
			outcome = "failed"
		}
		if !validAttemptOutcome[outcome] {
			return n, fmt.Errorf("attempt outcome 只能是 failed/blocked/negative/partial，收到 %q", outcome)
		}
		_, err := s.db.Exec(`INSERT INTO attempts
			(space_id, exploration_id, intent_id, host, technique, target, outcome, note, evidence, evidence_node_id)
			VALUES ($1,$2,NULLIF($3,0),$4,$5,$6,$7,$8,$9,NULLIF($10,0))`,
			s.SpaceID(), s.expID, a.IntentID, host, tech, a.Target, outcome, a.Note, a.Evidence, a.EvidenceNodeID)
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// AttemptDigest 返回本空间最近失败尝试的聚合摘要（host×technique），按次数降序。
//
// 这是每轮注入 planner 的紧凑视图（每行 ~80 字），取代"读几十条 fact 自己归纳"。
func (s *ExplorationStore) AttemptDigest(limit int) ([]AttemptDigestRow, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`
		SELECT host, technique,
		       (array_agg(outcome ORDER BY created_at DESC))[1] AS outcome,
		       count(*) AS times,
		       (array_agg(note ORDER BY created_at DESC))[1] AS note,
		       max(created_at)::text
		FROM attempts
		WHERE space_id=$1
		GROUP BY host, technique
		ORDER BY count(*) DESC, max(created_at) DESC
		LIMIT $2`, s.SpaceID(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttemptDigestRow
	for rows.Next() {
		var r AttemptDigestRow
		if err := rows.Scan(&r.Host, &r.Technique, &r.Outcome, &r.Times, &r.Note, &r.LastAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AttemptStats 按 outcome 统计，让 planner 一眼看出"失败多少、被条件卡住多少"。
func (s *ExplorationStore) AttemptStats() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT outcome, count(*) FROM attempts WHERE space_id=$1 GROUP BY 1`, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// ListAttempts 按 host / technique / outcome 过滤查询明细（排查"这条线到底试过什么"）。
func (s *ExplorationStore) ListAttempts(host, technique, outcome string, limit int) ([]Attempt, error) {
	if limit <= 0 {
		limit = 50
	}
	args := []any{s.SpaceID()}
	w := "space_id=$1"
	for _, f := range []struct{ col, val string }{
		{"host", host}, {"technique", technique}, {"outcome", outcome},
	} {
		if v := strings.TrimSpace(f.val); v != "" {
			args = append(args, v)
			w += fmt.Sprintf(" AND %s=$%d", f.col, len(args))
		}
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT `+attemptCols+` FROM attempts WHERE `+w+
		fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		var a Attempt
		if err := rows.Scan(&a.ID, &a.SpaceID, &a.ExplorationID, &a.IntentID, &a.Host, &a.Technique,
			&a.Target, &a.Outcome, &a.Note, &a.Evidence, &a.EvidenceNodeID, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// distinctPositiveIntents 收集 items 里非零的 intent_id（去重），用于一次性校验归属。
func distinctPositiveIntents(items []Attempt) []int64 {
	seen := map[int64]bool{}
	out := make([]int64, 0, len(items))
	for _, a := range items {
		if a.IntentID > 0 && !seen[a.IntentID] {
			seen[a.IntentID] = true
			out = append(out, a.IntentID)
		}
	}
	return out
}

// IntentBelongsTo reports whether id is an intent node owned by this store's
// exploration and space. Callers use it to degrade gracefully (drop a bad
// optional reference) instead of losing the whole record.
func (s *ExplorationStore) IntentBelongsTo(id int64) (bool, error) {
	if id <= 0 {
		return false, nil
	}
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM exploration_nodes
		 WHERE id=$1 AND exploration_id=$2 AND kind='intent'
		   AND EXISTS (SELECT 1 FROM explorations e WHERE e.id=$2 AND e.space_id=$3))`,
		id, s.expID, s.SpaceID()).Scan(&exists)
	return exists, err
}
