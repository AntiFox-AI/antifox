package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
)

type RemovalValidationError struct{ Message string }

func (e *RemovalValidationError) Error() string { return e.Message }
func removalInvalid(message string) error       { return &RemovalValidationError{Message: message} }

var ErrRemovalPreviewChanged = errors.New("资产或规则已变化，请重新预览后再确认移除")

type DomainRemovalRequest struct {
	Domains       []string `json:"domains"`
	Mode          string   `json:"mode"`
	DSL           string   `json:"dsl,omitempty"`
	IPPolicy      string   `json:"ip_policy"`
	ExcludeFuture *bool    `json:"exclude_future,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	PreviewToken  string   `json:"preview_token,omitempty"`
}

type DomainRemovalResult struct {
	Domains           []string       `json:"domains"`
	Mode              string         `json:"mode"`
	IPPolicy          string         `json:"ip_policy"`
	ExcludeFuture     bool           `json:"exclude_future"`
	Counts            map[string]int `json:"counts"`
	Total             int            `json:"total"`
	RootCount         int            `json:"root_count"`
	SharedIPCount     int            `json:"shared_ip_count"`
	RelatedIPCount    int            `json:"related_ip_count"`
	IPUpdatedCount    int            `json:"ip_updated_count"`
	ExclusionsAdded   int            `json:"exclusions_added"`
	IPExclusionsAdded int            `json:"ip_exclusions_added"`
	PreviewToken      string         `json:"preview_token"`
}

type removalAsset struct {
	ID                      int64
	Type, Domain, Root, URL string
	IP, Updated             string
	Bindings, Records       []string
}

type domainRemovalPlan struct {
	Result     DomainRemovalResult
	Assets     []removalAsset
	DeleteIDs  []int64
	IPs        []string
	IPBindings map[int64][]string
	Targets    []removalAsset
}

type removalQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func normalRemovalRequest(req DomainRemovalRequest) (DomainRemovalRequest, error) {
	if req.Mode == "" {
		req.Mode = "remove"
	}
	if req.Mode != "remove" && req.Mode != "keep" && req.Mode != "filtered" {
		return req, removalInvalid("mode 必须是 remove、keep 或 filtered")
	}
	if req.IPPolicy == "" {
		req.IPPolicy = "remove"
	}
	if req.IPPolicy != "remove" && req.IPPolicy != "keep" && req.IPPolicy != "exclude" {
		return req, removalInvalid("ip_policy 必须是 remove、keep 或 exclude")
	}
	if req.ExcludeFuture == nil {
		enabled := true
		req.ExcludeFuture = &enabled
	}
	if len(req.Reason) > 2000 || len(req.DSL) > 16000 {
		return req, removalInvalid("原因或筛选表达式过长")
	}
	if req.Mode == "filtered" {
		if len(req.Domains) != 0 {
			return req, removalInvalid("filtered 模式不接受域名清单")
		}
	} else {
		var err error
		req.Domains, err = NormalizeRemovalDomains(req.Domains)
		if err != nil {
			return req, err
		}
	}
	if req.Mode != "filtered" && strings.TrimSpace(req.DSL) != "" {
		return req, removalInvalid("只有 filtered 模式可指定筛选表达式")
	}
	return req, nil
}

func matchesRemovalRoot(raw string, roots map[string]bool) bool {
	h := assetPrimaryHost(raw)
	for h != "" {
		if roots[h] {
			return true
		}
		dot := strings.IndexByte(h, '.')
		if dot < 0 {
			break
		}
		h = h[dot+1:]
	}
	return false
}

func (s *AssetStore) domainRemovalPlan(ctx context.Context, q removalQuery, req DomainRemovalRequest) (*domainRemovalPlan, error) {
	var err error
	req, err = normalRemovalRequest(req)
	if err != nil {
		return nil, err
	}
	p := &domainRemovalPlan{IPBindings: map[int64][]string{}}
	p.Result = DomainRemovalResult{Domains: []string{}, Mode: req.Mode, IPPolicy: req.IPPolicy,
		ExcludeFuture: *req.ExcludeFuture, Counts: map[string]int{"root_domain": 0, "subdomain": 0, "service": 0, "endpoint": 0, "ip": 0, "app": 0}}
	rows, err := q.QueryContext(ctx, `SELECT id,type,COALESCE(domain,''),COALESCE(root_domain,''),COALESCE(url,''),COALESCE(ip,''),array_to_json(bound_domains)::text,COALESCE(array_to_json(record_value)::text,'[]'),updated_at::text FROM assets WHERE space_id=$1 ORDER BY id`, s.spaceID)
	if err != nil {
		return nil, err
	}
	allRoots := map[string]bool{}
	for rows.Next() {
		var a removalAsset
		var bindings, records []byte
		if err := rows.Scan(&a.ID, &a.Type, &a.Domain, &a.Root, &a.URL, &a.IP, &bindings, &records, &a.Updated); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(bindings, &a.Bindings); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(records, &a.Records); err != nil {
			rows.Close()
			return nil, err
		}
		p.Assets = append(p.Assets, a)
		if a.Type == "root_domain" || a.Type == "subdomain" || a.Type == "service" || a.Type == "endpoint" {
			h := assetPrimaryHost(a.Root)
			if h == "" {
				h = assetPrimaryHost(a.URL)
				if h == "" {
					h = assetPrimaryHost(a.Domain)
				}
				h, _ = RootDomain(h)
			}
			if h != "" && net.ParseIP(h) == nil {
				allRoots[h] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	roots := map[string]bool{}
	switch req.Mode {
	case "remove":
		for _, h := range req.Domains {
			roots[h] = true
		}
	case "keep":
		keep := map[string]bool{}
		for _, h := range req.Domains {
			keep[h] = true
		}
		for h := range allRoots {
			if !matchesRemovalRoot(h, keep) {
				roots[h] = true
			}
		}
	case "filtered":
		node, parseErr := ParseDSL(req.DSL)
		if parseErr != nil {
			return nil, removalInvalid(parseErr.Error())
		}
		where, args, parseErr := buildDSLWhere(node)
		if parseErr != nil {
			return nil, removalInvalid(parseErr.Error())
		}
		args = append(args, s.spaceID)
		rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT domain FROM assets WHERE (%s) AND space_id=$%d AND type='root_domain' ORDER BY domain`, where, len(args)), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return nil, err
			}
			roots[assetPrimaryHost(h)] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	for h := range roots {
		p.Result.Domains = append(p.Result.Domains, h)
	}
	sort.Strings(p.Result.Domains)
	p.Result.RootCount = len(p.Result.Domains)
	if p.Result.RootCount == 0 {
		return nil, removalInvalid("没有匹配的待移除根域名")
	}
	if p.Result.RootCount > 10000 {
		return nil, removalInvalid("单次最多移除 10000 个根域名，请缩小范围")
	}
	selected := map[int64]bool{}
	ipset := map[string]bool{}
	addIP := func(raw string) {
		if ip := net.ParseIP(strings.TrimSpace(raw)); ip != nil {
			ipset[ip.String()] = true
		}
	}
	for _, a := range p.Assets {
		if a.Type == "ip" {
			for _, h := range a.Bindings {
				if matchesRemovalRoot(h, roots) {
					addIP(a.IP)
					break
				}
			}
			continue
		}
		if a.Type != "root_domain" && a.Type != "subdomain" && a.Type != "service" && a.Type != "endpoint" {
			continue
		}
		if matchesRemovalRoot(a.Root, roots) || matchesRemovalRoot(a.Domain, roots) || matchesRemovalRoot(a.URL, roots) {
			selected[a.ID] = true
			addIP(a.IP)
			for _, record := range a.Records {
				for _, part := range strings.Split(record, ",") {
					addIP(part)
				}
			}
		}
	}
	shared := map[string]bool{}
	for _, a := range p.Assets {
		ip := assetPrimaryHost(a.IP)
		if ip == "" {
			ip = assetPrimaryHost(a.URL)
			if ip == "" {
				ip = assetPrimaryHost(a.Domain)
			}
		}
		if !ipset[ip] {
			continue
		}
		if a.Type == "ip" {
			for _, h := range a.Bindings {
				if !matchesRemovalRoot(h, roots) {
					shared[ip] = true
				}
			}
			if req.IPPolicy == "keep" {
				kept := []string{}
				for _, h := range a.Bindings {
					if !matchesRemovalRoot(h, roots) {
						kept = append(kept, h)
					}
				}
				if len(kept) != len(a.Bindings) {
					p.IPBindings[a.ID] = kept
				}
			} else {
				selected[a.ID] = true
			}
		} else if !selected[a.ID] && (a.Type == "service" || a.Type == "endpoint") {
			h := assetPrimaryHost(a.URL)
			if h == "" {
				h = assetPrimaryHost(a.Domain)
			}
			if h == "" || net.ParseIP(h) != nil {
				if req.IPPolicy != "keep" {
					selected[a.ID] = true
				}
			} else {
				shared[ip] = true
			}
		}
	}
	for ip := range ipset {
		p.IPs = append(p.IPs, ip)
	}
	sort.Strings(p.IPs)
	p.Result.RelatedIPCount = len(ipset)
	p.Result.SharedIPCount = len(shared)
	p.Result.IPUpdatedCount = len(p.IPBindings)
	for _, a := range p.Assets {
		if selected[a.ID] {
			p.DeleteIDs = append(p.DeleteIDs, a.ID)
			p.Targets = append(p.Targets, a)
			p.Result.Counts[a.Type]++
			p.Result.Total++
		} else if _, ok := p.IPBindings[a.ID]; ok {
			p.Targets = append(p.Targets, a)
		}
	}
	exclusions, err := q.QueryContext(ctx, `SELECT kind,value,created_at::text FROM asset_exclusions WHERE space_id=$1 ORDER BY kind,value`, s.spaceID)
	if err != nil {
		return nil, err
	}
	exclusionState := []string{}
	existingExclusions := map[string]bool{}
	for exclusions.Next() {
		var kind, value, stamp string
		if err := exclusions.Scan(&kind, &value, &stamp); err != nil {
			exclusions.Close()
			return nil, err
		}
		exclusionState = append(exclusionState, kind+":"+value+":"+stamp)
		existingExclusions[kind+":"+value] = true
	}
	if err := exclusions.Err(); err != nil {
		exclusions.Close()
		return nil, err
	}
	exclusions.Close()
	if p.Result.ExcludeFuture {
		for _, root := range p.Result.Domains {
			if !existingExclusions["domain:"+root] {
				p.Result.ExclusionsAdded++
			}
		}
	}
	if p.Result.IPPolicy == "exclude" {
		for _, ip := range p.IPs {
			if !existingExclusions["ip:"+ip] {
				p.Result.IPExclusionsAdded++
			}
		}
	}
	// Hash the exact target identities + versions, options, scope and exclusion state.
	// New matching assets, altered bindings, or a changed rule invalidate confirmation.
	payload, _ := json.Marshal(struct {
		Space                  int64
		Request                DomainRemovalRequest
		Roots, IPs, Exclusions []string
		Targets                []removalAsset
	}{s.spaceID, DomainRemovalRequest{Domains: req.Domains, Mode: req.Mode, DSL: req.DSL, IPPolicy: req.IPPolicy, ExcludeFuture: req.ExcludeFuture, Reason: req.Reason}, p.Result.Domains, p.IPs, exclusionState, p.Targets})
	hash := sha256.Sum256(payload)
	p.Result.PreviewToken = hex.EncodeToString(hash[:])
	return p, nil
}

func (s *AssetStore) PreviewDomainRemoval(ctx context.Context, req DomainRemovalRequest) (*DomainRemovalResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	p, err := s.domainRemovalPlan(ctx, tx, req)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &p.Result, nil
}

func (s *AssetStore) RemoveRootDomains(ctx context.Context, req DomainRemovalRequest, actor string) (*DomainRemovalResult, error) {
	if len(req.PreviewToken) != 64 {
		return nil, removalInvalid("请先预览并确认移除范围")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Block concurrent writes only during confirmation; no lock is held while a
	// human reads the preview. Writers resume against the newly installed rules.
	if _, err = tx.ExecContext(ctx, `LOCK TABLE assets,asset_exclusions IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, err
	}
	p, err := s.domainRemovalPlan(ctx, tx, req)
	if err != nil {
		return nil, err
	}
	if p.Result.PreviewToken != req.PreviewToken {
		return nil, ErrRemovalPreviewChanged
	}
	for id, bindings := range p.IPBindings {
		if _, err = tx.ExecContext(ctx, `UPDATE assets SET bound_domains=$1::text[] WHERE space_id=$2 AND id=$3`, marshalStringArray(bindings), s.spaceID, id); err != nil {
			return nil, err
		}
	}
	ids := marshalInt64Array(p.DeleteIDs)
	// Preserve human-authored research and all findings/history. Only generated
	// asset/parameter mirrors are removed so they cannot re-seed a removed branch.
	if _, err = tx.ExecContext(ctx, `DELETE FROM research_records WHERE space_id=$1 AND source_asset_id=ANY($2::bigint[]) AND NOT manually_edited AND kind IN ('asset','endpoint','parameter')`, s.spaceID, ids); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE research_records SET source_asset_id=NULL,context=context||'{"source_asset_removed":true}'::jsonb WHERE space_id=$1 AND source_asset_id=ANY($2::bigint[])`, s.spaceID, ids); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM assets WHERE space_id=$1 AND id=ANY($2::bigint[])`, s.spaceID, ids); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM coverage WHERE space_id=$1 AND EXISTS (SELECT 1 FROM unnest($2::text[]) r WHERE asset_scope_host(coverage.root_domain)=r OR right(asset_scope_host(coverage.root_domain),length(r)+1)='.'||r)`, s.spaceID, marshalStringArray(p.Result.Domains)); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE xss_candidates SET status='rejected',reason='资产已由用户移除',verified_at=now() WHERE space_id=$1 AND status='pending' AND (EXISTS(SELECT 1 FROM unnest($2::text[]) r WHERE asset_scope_host(url)=r OR right(asset_scope_host(url),length(r)+1)='.'||r) OR ($3<> 'keep' AND asset_scope_host(url)=ANY($4::text[])))`, s.spaceID, marshalStringArray(p.Result.Domains), p.Result.IPPolicy, marshalStringArray(p.IPs)); err != nil {
		return nil, err
	}
	if p.Result.ExcludeFuture {
		// Count only this operation's inserts; the preview estimate is discarded.
		p.Result.ExclusionsAdded = 0
		for _, root := range p.Result.Domains {
			res, err := tx.ExecContext(ctx, `INSERT INTO asset_exclusions(space_id,kind,value,reason,created_by) VALUES($1,'domain',$2,$3,$4) ON CONFLICT DO NOTHING`, s.spaceID, root, req.Reason, actor)
			if err != nil {
				return nil, err
			}
			n, _ := res.RowsAffected()
			p.Result.ExclusionsAdded += int(n)
		}
	}
	if p.Result.IPPolicy == "exclude" {
		p.Result.IPExclusionsAdded = 0
		for _, ip := range p.IPs {
			res, err := tx.ExecContext(ctx, `INSERT INTO asset_exclusions(space_id,kind,value,reason,created_by) VALUES($1,'ip',$2,$3,$4) ON CONFLICT DO NOTHING`, s.spaceID, ip, req.Reason, actor)
			if err != nil {
				return nil, err
			}
			n, _ := res.RowsAffected()
			p.Result.IPExclusionsAdded += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &p.Result, nil
}

func marshalInt64Array(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return "{" + strings.Join(parts, ",") + "}"
}
