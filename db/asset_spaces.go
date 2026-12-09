package db

import (
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed asset_spaces_schema.sql
var assetSpacesSchemaSQL string

//go:embed asset_quality_schema.sql
var assetQualitySchemaSQL string

// InitAssetSpacesSchema replaces the historical global uniqueness keys. Call
// after the base schema and InitSpacesSchema have added space_id to all tables.
// It is idempotent, including after schema.sql has been applied again.
func (d *DB) InitAssetSpacesSchema() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(assetSpacesSchemaSQL); err != nil {
		return fmt.Errorf("apply asset spaces schema: %w", err)
	}
	// The exclusion table + trigger depend on assets.spaces; they are part of the
	// same asset-scope migration so no environment can have assets without them.
	if _, err := tx.Exec(assetExclusionsSchemaSQL); err != nil {
		return fmt.Errorf("apply asset exclusions schema: %w", err)
	}
	if _, err := tx.Exec(assetQualitySchemaSQL); err != nil {
		return fmt.Errorf("apply asset quality schema: %w", err)
	}
	return tx.Commit()
}

func (s *CompanyStore) requireCompany(id int64) error {
	var exists bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM companies WHERE id = $1 AND space_id = $2)`, id, s.spaceID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("company %d does not belong to space %d", id, s.spaceID)
	}
	return nil
}

func (s *AssetStore) validateAssetIDs(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	args := make([]any, len(ids)+1)
	args[0] = s.spaceID
	placeholders := make([]string, len(ids))
	for i, id := range ids {
		args[i+1] = id
		placeholders[i] = fmt.Sprintf("$%d", i+2)
	}
	var id int64
	err := s.db.QueryRow("SELECT id FROM assets WHERE space_id <> $1 AND id IN ("+strings.Join(placeholders, ",")+") LIMIT 1", args...).Scan(&id)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("asset %d does not belong to space %d", id, s.spaceID)
}

// task_ids historically allows unbound IDs. Preserve those, but reject a task
// that exists in another space before any upsert or automatic side effect.
func (s *AssetStore) validateTaskSpace(id int64) error {
	if id <= 0 {
		return nil
	}
	var spaceID int64
	err := s.db.QueryRow(`SELECT space_id FROM tasks WHERE id = $1`, id).Scan(&spaceID)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if spaceID != s.spaceID {
		return fmt.Errorf("task %d does not belong to space %d", id, s.spaceID)
	}
	return nil
}
