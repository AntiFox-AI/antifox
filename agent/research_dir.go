package agent

import (
	"path/filepath"
	"strconv"
)

// ResearchDir keeps run artifacts and memory inside their research container,
// including legacy space 1. Historical unscoped artifacts are never auto-loaded.
func ResearchDir(base string, id int64) string {
	if id <= 0 {
		id = 1
	}
	return filepath.Join(base, "spaces", strconv.FormatInt(id, 10))
}
