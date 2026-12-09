package traffic

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	actool "antifox/engine/tool"
)

// SpaceID identifies the filesystem and listener owning this view.
func (t *Traffic) SpaceID() int64 { return t.spaceID }

// ForSpace returns a cached, physically isolated recording proxy. The legacy
// directory belongs to space 1. Other spaces never query that directory/index.
// Creation is serialized with shutdown and global upstream updates; a child is
// published only after its listener has accepted a readiness connection.
func (t *Traffic) ForSpace(id int64) (*Traffic, error) {
	if t == nil {
		return nil, fmt.Errorf("traffic capture is unavailable")
	}
	if id <= 0 {
		return nil, fmt.Errorf("invalid traffic space id %d", id)
	}
	if t.root != nil {
		return t.root.ForSpace(id)
	}
	t.scopeMu.Lock()
	defer t.scopeMu.Unlock()
	if t.closed {
		return nil, fmt.Errorf("traffic store is closed")
	}
	if id == 1 {
		if t.deleted.Load() {
			return nil, fmt.Errorf("traffic space 1 was deleted")
		}
		return t, nil
	}
	if child := t.children[id]; child != nil {
		return child, nil
	}
	dir := filepath.Join(t.dir, "_spaces", "space-"+strconv.FormatInt(id, 10))
	var lastErr error
	// go-mitmproxy owns its listener and exposes no Serve(net.Listener). Reserve a
	// loopback port, release it immediately before Start, and retry bind collisions.
	for attempt := 0; attempt < 4; attempt++ {
		reservation, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		addr := reservation.Addr().String()
		child, err := Open(dir, addr)
		if err != nil {
			reservation.Close()
			return nil, err
		}
		child.root, child.spaceID = t, id
		child.upstream.Store(t.upstream.Load())
		reservation.Close()
		result := make(chan error, 1)
		go func() { result <- child.Start() }()
		if err := child.waitReady(result); err != nil {
			lastErr = err
			_ = child.Close()
			continue
		}
		if t.children == nil {
			t.children = make(map[int64]*Traffic)
		}
		t.children[id] = child
		return child, nil
	}
	return nil, fmt.Errorf("start traffic space %d: %w", id, lastErr)
}

func (t *Traffic) waitReady(result <-chan error) error {
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-result:
			if err == nil {
				err = fmt.Errorf("traffic proxy exited before readiness")
			}
			return err
		case <-deadline.C:
			return fmt.Errorf("traffic proxy %s readiness timed out", t.addr)
		case <-ticker.C:
			conn, err := net.DialTimeout("tcp", t.addr, 50*time.Millisecond)
			if err != nil {
				continue
			}
			conn.Close()
		case <-t.ready:
			// Readiness comes from this instance's addon, not just an open TCP port.
			select {
			case err := <-result:
				if err == nil {
					err = fmt.Errorf("traffic proxy exited during startup")
				}
				return err
			default:
				return nil
			}
		}
	}
}

// ProxyForSpace returns both parts of the per-run proxy configuration. Callers
// must propagate errors instead of silently routing a space into the legacy proxy.
func (t *Traffic) ProxyForSpace(id int64) (addr, caCert string, err error) {
	scoped, err := t.ForSpace(id)
	if err != nil {
		return "", "", err
	}
	return scoped.ProxyAddr(), scoped.CACertPath(), nil
}

// ToolsForSpace binds both traffic_search and traffic_get to one index. Host
// assembly calls this with the space extracted from its execution context.
func (t *Traffic) ToolsForSpace(id int64) ([]actool.CoreTool, error) {
	scoped, err := t.ForSpace(id)
	if err != nil {
		return nil, err
	}
	return scoped.Tools(), nil
}

// applyUpstream changes this view and existing children atomically with respect
// to child creation. A later child inherits the same upstream snapshot.
func (t *Traffic) applyUpstream(u *url.URL) {
	t.scopeMu.Lock()
	defer t.scopeMu.Unlock()
	t.upstream.Store(u)
	for _, child := range t.children {
		child.upstream.Store(u)
	}
}

// CloseSpace evicts one child and closes its index and CONNECT streams before
// the host removes its directory. Space 1 instead clears legacy data while
// retaining the root manager, CA, index and child spaces.
func (t *Traffic) CloseSpace(id int64) error {
	if t == nil {
		return nil
	}
	if id <= 0 {
		return fmt.Errorf("invalid traffic space id %d", id)
	}
	if t.root != nil {
		return t.root.CloseSpace(id)
	}
	t.scopeMu.Lock()
	defer t.scopeMu.Unlock()
	if id == 1 {
		return t.clearLegacySpace()
	}
	child := t.children[id]
	if child == nil {
		return nil
	}
	delete(t.children, id)
	return child.Close()
}

// clearLegacySpace is called with the root scopeMu held, after the host commits
// space deletion. It disables legacy capture, but keeps the pool and child manager.
func (t *Traffic) clearLegacySpace() error {
	root, err := checkedTrafficRoot(t.dir)
	if err != nil {
		return err
	}
	t.captureMu.Lock()
	defer t.captureMu.Unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	targets := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.Name() != "_blobs" && (strings.HasPrefix(entry.Name(), "_") || !entry.IsDir()) {
			continue
		}
		target, err := checkedTrafficChild(root, entry.Name())
		if err != nil {
			return err
		}
		targets = append(targets, target)
	}
	t.deleted.Store(true)
	t.connMu.Lock()
	t.connsClosed = true
	conns := make([]net.Conn, 0, len(t.conns))
	for conn := range t.conns {
		conns = append(conns, conn)
	}
	t.connMu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
	t.wmu.Lock()
	tx, err := t.db.Begin()
	if err == nil {
		_, err = tx.Exec("DELETE FROM exchanges")
		if err == nil && t.ftsOK {
			_, err = tx.Exec("DELETE FROM bodies")
		}
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
	}
	t.wmu.Unlock()
	if err != nil {
		return err
	}
	for _, target := range targets {
		// Targets were resolved and checked above. RemoveAll removes nested symlinks
		// themselves; it never follows them out of a captured host directory.
		if err := os.RemoveAll(target); err != nil {
			return err
		}
	}
	_, err = t.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

func checkedTrafficRoot(dir string) (string, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if real != root {
		return "", fmt.Errorf("traffic root contains symlink: %s", root)
	}
	return root, nil
}

func checkedTrafficChild(root, name string) (string, error) {
	target := filepath.Join(root, name)
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("traffic deletion target outside root: %s", target)
	}
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		return target, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("traffic deletion target is symlink: %s", target)
	}
	real, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", err
	}
	if real != target {
		return "", fmt.Errorf("traffic deletion target contains symlink: %s", target)
	}
	return target, nil
}

// DeleteSpaceData must run after the host commits the space deletion. Child data
// can also be removed by the host after CloseSpace; legacy cleanup stays here.
func (t *Traffic) DeleteSpaceData(id int64) error {
	if t == nil {
		return nil
	}
	if t.root != nil {
		return t.root.DeleteSpaceData(id)
	}
	if id == 1 {
		return t.CloseSpace(id)
	}
	if id <= 0 {
		return fmt.Errorf("invalid traffic space id %d", id)
	}
	t.scopeMu.Lock()
	defer t.scopeMu.Unlock()
	root, err := checkedTrafficRoot(t.dir)
	if err != nil {
		return err
	}
	target, err := checkedTrafficChild(root, filepath.Join("_spaces", "space-"+strconv.FormatInt(id, 10)))
	if err != nil {
		return err
	}
	if child := t.children[id]; child != nil {
		if err := child.Close(); err != nil {
			return err
		}
		delete(t.children, id)
	}
	return os.RemoveAll(target)
}
