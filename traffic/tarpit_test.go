package traffic

import (
	"strconv"
	"testing"
)

func TestTarpitDetection(t *testing.T) {
	tr := &Traffic{}
	const host = "127.0.0.1"

	// A wall: identical response to repeated probes → flagged (after enough hits).
	for i := 0; i < tarpitMinProbes+2; i++ {
		tr.noteResponse(host, "/admin/exec", 200, "uid=0(root) gid=0(root)")
	}
	if !tr.IsTarpit("http://127.0.0.1:8092/admin/exec?cmd=whoami") {
		t.Error("constant-response endpoint should be flagged as tarpit")
	}

	// A real endpoint: responses vary with input → must NOT be flagged (else we'd cut off
	// legitimate testing / enumeration).
	for i := 0; i < tarpitMinProbes+5; i++ {
		tr.noteResponse(host, "/search.php", 200, "rows for q="+strconv.Itoa(i))
	}
	if tr.IsTarpit("http://127.0.0.1:8092/search.php?q=1") {
		t.Error("a varying endpoint must NOT be flagged as tarpit")
	}

	// Too few probes → not yet judged (avoid premature cutoff).
	tr.noteResponse(host, "/fresh", 200, "x")
	tr.noteResponse(host, "/fresh", 200, "x")
	if tr.IsTarpit("http://127.0.0.1:8092/fresh") {
		t.Error("too few probes should not trip tarpit")
	}

	// Query string is ignored (same path, constant body → still a wall).
	if !tr.IsTarpit("http://127.0.0.1:8092/admin/exec") {
		t.Error("tarpit keying must ignore the query string")
	}
}
