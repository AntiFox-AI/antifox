package server

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestDockerSandboxExec is a Docker-gated integration test for the sandbox: it
// creates a disposable sandbox, runs a command inside it via Command (docker exec),
// and verifies the command executes in the container (not on the host), then Close
// destroys it. Set ANTIFOX_SANDBOX_TEST_IMAGE to a locally-available image with a
// POSIX shell (e.g. ghcr.io/antifox-ai/antifox:latest); skipped otherwise.
func TestDockerSandboxExec(t *testing.T) {
	img := os.Getenv("ANTIFOX_SANDBOX_TEST_IMAGE")
	if img == "" {
		t.Skip("set ANTIFOX_SANDBOX_TEST_IMAGE to a local image to run the Docker sandbox test")
	}
	if err := DockerAvailable(); err != nil {
		t.Skip("docker unavailable: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	scratch := t.TempDir()
	// drop a marker only visible if the container really mounts /work
	_ = os.WriteFile(scratch+"/marker.txt", []byte("hello-from-host\n"), 0o644)

	sb, err := NewDockerSandbox(ctx, SandboxConfig{
		TaskID:     "itest",
		Image:      img,
		ScratchDir: scratch,
		ProxyPort:  "8788",
	})
	if err != nil {
		t.Fatalf("NewDockerSandbox: %v", err)
	}
	defer sb.Close()

	// 1) command runs INSIDE the container: its hostname == container name-ish, and
	//    it sees the bind-mounted scratch marker + the baked proxy env.
	run := func(cmd string) string {
		c := sb.Command(ctx, "sh", []string{"-c"}, cmd, "", nil)
		var buf bytes.Buffer
		c.Stdout, c.Stderr = &buf, &buf
		_ = c.Run()
		return strings.TrimSpace(buf.String())
	}
	hostName, _ := os.Hostname()
	cHost := run("hostname")
	if cHost == "" || cHost == hostName {
		t.Errorf("expected container hostname (≠ host %q), got %q", hostName, cHost)
	}
	if got := run("cat " + scratch + "/marker.txt"); !strings.Contains(got, "hello-from-host") {
		t.Errorf("scratch bind-mount not visible in container at same path: %q", got)
	}
	if got := run("printenv HTTP_PROXY"); !strings.Contains(got, "8788") {
		t.Errorf("proxy env not baked into container: %q", got)
	}
	// 2) host secrets must NOT be present in the container env.
	if got := run("printenv ANTIFOX_PG_DSN || echo NONE"); strings.Contains(got, "postgres") {
		t.Errorf("host secret leaked into sandbox env: %q", got)
	}

	// 3) Close destroys the container.
	if err := sb.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	out, _ := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", sb.name).CombinedOutput()
	if strings.TrimSpace(string(out)) == "true" {
		t.Errorf("container still running after Close")
	}
}
