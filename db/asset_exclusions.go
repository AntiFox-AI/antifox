package db

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

//go:embed asset_exclusions_schema.sql
var assetExclusionsSchemaSQL string

func (d *DB) InitAssetExclusionsSchema() error {
	_, err := d.Exec(assetExclusionsSchemaSQL)
	return err
}

// ErrAssetExcluded is a deliberate scope decision, not a collector failure.
var ErrAssetExcluded = errors.New("资产已被当前空间的排除规则拦截")

func IsAssetExcluded(err error) bool {
	if errors.Is(err, ErrAssetExcluded) {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "asset_scope_excluded"
}

func assetPrimaryHost(raw string) string {
	h := strings.TrimSpace(raw)
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil {
			h = u.Hostname()
		}
	} else if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = DomainKey(strings.Trim(h, "[]"))
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	if ascii, err := idna.Lookup.ToASCII(h); err == nil {
		h = strings.ToLower(ascii)
	}
	return h
}

func domainWithin(host, root string) bool {
	return host == root || strings.HasSuffix(host, "."+root)
}

// CheckAssetAllowed checks primary identity (not a named host's shared IP).
// This happens before upsert side effects; the database trigger is the final
// concurrency/direct-SQL backstop.
func (s *AssetStore) CheckAssetAllowed(ctx context.Context, raw string) error {
	h := assetPrimaryHost(raw)
	if h == "" {
		return nil
	}
	var excluded bool
	if err := s.db.QueryRowContext(ctx, `SELECT asset_scope_excluded($1,$2)`, s.spaceID, h).Scan(&excluded); err != nil {
		return err
	}
	if excluded {
		return fmt.Errorf("%w: %s", ErrAssetExcluded, h)
	}
	return nil
}

func (s *AssetStore) allowedIPBindings(ctx context.Context, domains []string) ([]string, error) {
	out := make([]string, 0, len(domains))
	for _, domain := range domains {
		if err := s.CheckAssetAllowed(ctx, domain); err != nil {
			if IsAssetExcluded(err) {
				continue
			}
			return nil, err
		}
		out = append(out, assetPrimaryHost(domain))
	}
	if len(domains) > 0 && len(out) == 0 {
		return nil, fmt.Errorf("%w: 所有绑定域名均已被排除", ErrAssetExcluded)
	}
	return out, nil
}

type AssetExclusion struct {
	Kind      string    `json:"kind"`
	Value     string    `json:"value"`
	Reason    string    `json:"reason"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *AssetStore) ListAssetExclusions(ctx context.Context) ([]AssetExclusion, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind,value,reason,created_by,created_at FROM asset_exclusions WHERE space_id=$1 ORDER BY created_at DESC,kind,value`, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AssetExclusion{}
	for rows.Next() {
		var e AssetExclusion
		if err := rows.Scan(&e.Kind, &e.Value, &e.Reason, &e.CreatedBy, &e.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}

func (s *AssetStore) DeleteAssetExclusions(ctx context.Context, kind string, values []string) (int64, error) {
	if kind != "domain" && kind != "ip" {
		return 0, removalInvalid("kind 必须是 domain 或 ip")
	}
	if len(values) == 0 || len(values) > 10000 {
		return 0, removalInvalid("请选择 1–10000 条排除规则")
	}
	var err error
	if kind == "domain" {
		values, err = NormalizeRemovalDomains(values)
		if err != nil {
			return 0, err
		}
	} else {
		for i, raw := range values {
			ip := net.ParseIP(strings.TrimSpace(raw))
			if ip == nil {
				return 0, removalInvalid("无效 IP: " + raw)
			}
			values[i] = ip.String()
		}
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM asset_exclusions WHERE space_id=$1 AND kind=$2 AND value=ANY($3::text[])`, s.spaceID, kind, marshalStringArray(values))
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func NormalizeRemovalDomains(input []string) ([]string, error) {
	if len(input) == 0 || len(input) > 10000 {
		return nil, removalInvalid("请输入 1–10000 个根域名")
	}
	seen := map[string]bool{}
	for _, raw := range input {
		h := DomainKey(raw)
		ascii, err := idna.Lookup.ToASCII(h)
		if err != nil {
			return nil, removalInvalid("无效根域名: " + raw)
		}
		h = strings.ToLower(ascii)
		if len(h) > 253 || !strings.Contains(h, ".") || net.ParseIP(h) != nil {
			return nil, removalInvalid("请输入根域名而非 URL、IP 或子域名: " + raw)
		}
		for _, label := range strings.Split(h, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return nil, removalInvalid("无效根域名: " + raw)
			}
			for _, r := range label {
				if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
					return nil, removalInvalid("无效根域名: " + raw)
				}
			}
		}
		if suffix, _ := publicsuffix.PublicSuffix(h); suffix == h {
			return nil, removalInvalid("不能排除公共后缀: " + raw)
		}
		root, apex := RootDomain(h)
		if !apex || root != h {
			return nil, removalInvalid("请输入根域名，不自动扩大子域范围: " + raw)
		}
		seen[h] = true
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	sort.Strings(out)
	return out, nil
}
