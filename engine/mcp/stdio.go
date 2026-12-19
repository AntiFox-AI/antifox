package mcp

import (
	"context"
	"io"
	"os"
	"os/exec"
)

// EnvFilter, when set by the host, sanitizes the INHERITED process environment for a
// spawned stdio MCP server (e.g. strips platform secrets like the DB DSN). Mirrors
// engine/tool.EnvFilter. nil = inherit the parent environment unchanged. Explicitly
// declared server env (the env map below, e.g. a proxy CA path or a token the server
// legitimately needs) is appended AFTER filtering and is never stripped.
var EnvFilter func([]string) []string

// baseEnv is the (optionally sanitized) parent environment a spawned MCP inherits.
func baseEnv() []string {
	if EnvFilter != nil {
		return EnvFilter(os.Environ())
	}
	return os.Environ()
}

// buildEnv is the full environment for a spawned stdio MCP: the sanitized parent
// environment with the server's declared env appended (declared vars are never
// stripped, so a legitimately-needed proxy CA path / token survives the filter).
func buildEnv(extra map[string]string) []string {
	full := baseEnv()
	for k, v := range extra {
		full = append(full, k+"="+v)
	}
	return full
}

// stdioCloser shuts down a spawned MCP server process and its pipes.
type stdioCloser struct {
	cmd   *exec.Cmd
	stdin io.Closer
}

func (s *stdioCloser) Close() error {
	if s.stdin != nil {
		s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
	return nil
}

// NewStdioClient spawns an MCP server as a subprocess, performs the handshake,
// and returns a connected Client (FR-10.1). Call Close to terminate it.
//
// env holds extra environment variables (e.g. API tokens an MCP server needs)
// applied on top of the parent process environment; pass nil for none.
func NewStdioClient(ctx context.Context, server, command string, env map[string]string, args ...string) (*Client, error) {
	cmd := exec.Command(command, args...)
	// Always set cmd.Env (even with no declared env) so the inherited environment is
	// sanitized by EnvFilter: a nil cmd.Env would inherit the parent's FULL environment,
	// leaking platform secrets (ANTIFOX_PG_DSN, LLM/cloud/git tokens, …) into the MCP
	// server subprocess — the same containment the worker/custom-tool exec paths apply.
	cmd.Env = buildEnv(env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{
		server: server,
		conn:   newConn(stdout, stdin),
		closer: &stdioCloser{cmd: cmd, stdin: stdin},
	}
	if err := c.initialize(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// newClientWithConn builds a Client over an arbitrary transport (used by tests).
func newClientWithConn(ctx context.Context, server string, r io.Reader, w io.Writer, closer io.Closer) (*Client, error) {
	c := &Client{server: server, conn: newConn(r, w), closer: closer}
	if err := c.initialize(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
