package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"antifox/agent"
	"antifox/db"
)

// stubSandboxFactory swaps newSandboxFunc for the duration of a test so sandbox
// lifecycle transitions can be verified deterministically without a Docker daemon.
func stubSandboxFactory(t *testing.T, fn func(context.Context, SandboxConfig) (*DockerSandbox, error)) {
	t.Helper()
	prev := newSandboxFunc
	newSandboxFunc = fn
	t.Cleanup(func() { newSandboxFunc = prev })
}

func newTestServerNoPG(t *testing.T) (*Server, *Manager, *Engine, http.Handler) {
	t.Helper()
	m := &Manager{
		dir:   t.TempDir(),
		tasks: map[string]*Task{},
	}
	e := NewEngine(m)
	// Mark engine LLM-ready with non-nil planner/worker so taskStatus derives "running".
	e.UseLLM(&agent.Planner{}, &agent.Worker{})
	s := &Server{m: m, engine: e, ctx: context.Background()}

	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/tasks/{id}", s.editTask)
	mux.HandleFunc("POST /api/tasks/{id}/control", s.control)
	mux.HandleFunc("GET /api/tasks/{id}/sandbox", s.taskSandbox)
	return s, m, e, mux
}

func callJSON(h http.Handler, method, path string, body any) (int, map[string]any) {
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// TestEditTaskRejectsAntiPotToggleWhileRunning verifies the hard backend guard in
// editTask without requiring PostgreSQL or Docker: toggling antipot (false->true or
// true->false) on a running task must return 400 and leave task state untouched.
func TestEditTaskRejectsAntiPotToggleWhileRunning(t *testing.T) {
	_, m, e, h := newTestServerNoPG(t)

	tOff := &Task{ID: "101", Description: "target http://127.0.0.1:8080", Goal: "test", AntiPot: false, notify: make(chan struct{}, 1)}
	tOn := &Task{ID: "102", Description: "target http://127.0.0.1:8080", Goal: "test", AntiPot: true, notify: make(chan struct{}, 1)}
	m.tasks[tOff.ID] = tOff
	m.tasks[tOn.ID] = tOn
	e.started.Store(tOff.ID, true)
	e.started.Store(tOn.ID, true)

	// 1. running + antipot=false -> true must be rejected with 400.
	code, out := callJSON(h, "PATCH", "/api/tasks/"+tOff.ID, map[string]any{
		"name":        "t-off",
		"description": tOff.Description,
		"goal":        tOff.Goal,
		"antipot":     true,
	})
	if code != 400 {
		t.Fatalf("running false->true: got HTTP %d (%v), want 400", code, out)
	}
	if m.TaskAntiPot(tOff.ID) {
		t.Fatalf("running false->true mutated Task.AntiPot to true")
	}

	// 2. running + antipot=true -> false must also be rejected with 400.
	code, out = callJSON(h, "PATCH", "/api/tasks/"+tOn.ID, map[string]any{
		"name":        "t-on",
		"description": tOn.Description,
		"goal":        tOn.Goal,
		"antipot":     false,
	})
	if code != 400 {
		t.Fatalf("running true->false: got HTTP %d (%v), want 400", code, out)
	}
	if !m.TaskAntiPot(tOn.ID) {
		t.Fatalf("running true->false mutated Task.AntiPot to false")
	}
}

// TestEditTaskPartialPatchImmediateReapAndEgressCache verifies without PostgreSQL:
//   - partial PATCH omitting antipot preserves antipot=true on a running task (200)
//   - paused edit(true -> false) immediately reaps any active sandbox (200, active=false)
//   - UpdateTask immediately invalidates the 15s egressScopeCache so egressState reflects edits
func TestEditTaskPartialPatchImmediateReapAndEgressCache(t *testing.T) {
	stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
		return &DockerSandbox{
			workdir: cfg.ScratchDir,
			image:   cfg.Image,
			targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
			sealed:  cfg.Sealed,
			started: time.Now(),
		}, nil
	})

	_, m, e, h := newTestServerNoPG(t)
	tk := &Task{
		ID:          "103",
		Description: "target http://127.0.0.1:18080/",
		Goal:        "check",
		AntiPot:     true,
		notify:      make(chan struct{}, 1),
	}
	m.tasks[tk.ID] = tk
	e.started.Store(tk.ID, true)
	if err := e.ensureSandbox(context.Background(), tk); err != nil {
		t.Fatalf("ensureSandbox: %v", err)
	}

	// Prime the 15s egress scope cache with antipot=true and port 18080.
	_, loopPorts, antiTask := m.egressState()
	if antiTask != tk.ID {
		t.Fatalf("egressState antiTask = %q, want %q", antiTask, tk.ID)
	}
	if _, ok := loopPorts["18080"]; !ok {
		t.Fatalf("egressState missing initial port 18080: %v", loopPorts)
	}

	// 1. Partial PATCH on running antipot=true task omitting antipot succeeds and preserves true.
	code, out := callJSON(h, "PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "renamed-partial",
		"description": "target http://127.0.0.1:19090/",
		"goal":        tk.Goal,
	})
	if code != 200 || !m.TaskAntiPot(tk.ID) {
		t.Fatalf("partial PATCH omitting antipot: HTTP %d (%v), antipot=%v", code, out, m.TaskAntiPot(tk.ID))
	}
	// Cache must be invalidated immediately (port 19090 visible without waiting 15s).
	_, loopPorts, antiTask = m.egressState()
	if antiTask != tk.ID {
		t.Fatalf("after partial PATCH antiTask = %q, want %q", antiTask, tk.ID)
	}
	if _, ok := loopPorts["19090"]; !ok {
		t.Fatalf("expected egress cache invalidated with new port 19090, got %v", loopPorts)
	}

	// 2. Pause -> edit(true -> false) immediately reaps the sandbox and clears egress antiTask.
	code, _ = callJSON(h, "POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "pause"})
	if code != 200 {
		t.Fatalf("pause: HTTP %d", code)
	}
	code, out = callJSON(h, "PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "disabled-paused",
		"description": "target http://127.0.0.1:19090/",
		"goal":        tk.Goal,
		"antipot":     false,
	})
	if code != 200 {
		t.Fatalf("paused true->false: HTTP %d (%v)", code, out)
	}
	code, sb := callJSON(h, "GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
	if code != 200 || sb["antipot"] != false || sb["active"] != false || sb["starting"] != false {
		t.Fatalf("expected sandbox immediately reaped, got HTTP %d %v", code, sb)
	}
	_, _, antiTask = m.egressState()
	if antiTask != "" {
		t.Fatalf("expected egress cache invalidated (antiTask empty), got %q", antiTask)
	}
}

// TestSyncSandboxPauseToggleResume verifies sandbox reconciliation across pause ->
// edit(antipot) -> resume without requiring PostgreSQL or Docker.
func TestSyncSandboxPauseToggleResume(t *testing.T) {
	created := 0
	stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
		created++
		return &DockerSandbox{
			workdir: cfg.ScratchDir,
			image:   cfg.Image,
			targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
			sealed:  cfg.Sealed,
			started: time.Now(),
		}, nil
	})

	m := &Manager{
		dir:   t.TempDir(),
		tasks: map[string]*Task{},
	}
	e := NewEngine(m)
	tk := &Task{ID: "201", Description: "test http://127.0.0.1:18080/", Goal: "check", AntiPot: false}
	m.tasks[tk.ID] = tk

	// Start with antipot=false: no sandbox active.
	if !e.syncSandbox(context.Background(), tk) {
		t.Fatal("syncSandbox(false) returned false")
	}
	if _, _, _, _, _, active := e.SandboxStatus(tk.ID); active {
		t.Fatal("expected inactive sandbox when antipot=false")
	}

	// Pause -> toggle antipot false->true -> resume reconciles and brings up sandbox.
	tk.AntiPot = true
	if !e.syncSandbox(context.Background(), tk) {
		t.Fatal("syncSandbox(true) returned false")
	}
	_, _, targets, sealed, _, active := e.SandboxStatus(tk.ID)
	if !active || !sealed || targets != 1 || created != 1 {
		t.Fatalf("expected active sealed sandbox (targets=1, created=1), got active=%v sealed=%v targets=%d created=%d",
			active, sealed, targets, created)
	}

	// Idempotent re-sync does not recreate the live sandbox.
	if !e.syncSandbox(context.Background(), tk) || created != 1 {
		t.Fatalf("expected idempotent syncSandbox (created=1), got created=%d", created)
	}

	// Pause -> toggle antipot true->false -> resume reaps the leftover sandbox.
	tk.AntiPot = false
	if !e.syncSandbox(context.Background(), tk) {
		t.Fatal("syncSandbox(false after true) returned false")
	}
	if _, _, _, _, _, active := e.SandboxStatus(tk.ID); active {
		t.Fatal("expected sandbox to be reaped after disabling antipot")
	}
}

// TestEnsureSandboxConcurrentDedupAndCancelCleanup exercises ensureSandbox under
// -race with a channel-gated stubSandboxFactory:
//   - concurrent callers for the same task deduplicate to a single factory call while
//     /sandbox truthfully reports starting=true, active=false
//   - if antipot is disabled or the task enters a terminal state while startup is
//     in flight, the newly constructed sandbox is cleaned up immediately (not stored)
func TestEnsureSandboxConcurrentDedupAndCancelCleanup(t *testing.T) {
	t.Run("concurrent dedup and starting status", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var calls atomic.Int32

		stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
			if calls.Add(1) == 1 {
				close(entered)
			}
			<-release
			return &DockerSandbox{
				workdir: cfg.ScratchDir,
				image:   cfg.Image,
				targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
				sealed:  cfg.Sealed,
				started: time.Now(),
			}, nil
		})

		_, m, e, h := newTestServerNoPG(t)
		tk := &Task{ID: "301", Description: "target http://127.0.0.1:18080/", Goal: "check", AntiPot: true, notify: make(chan struct{}, 1)}
		m.tasks[tk.ID] = tk

		var wg sync.WaitGroup
		wg.Add(2)
		for range 2 {
			go func() {
				defer wg.Done()
				if err := e.ensureSandbox(context.Background(), tk); err != nil {
					t.Errorf("ensureSandbox: %v", err)
				}
			}()
		}

		<-entered
		// While blocked in container startup, /sandbox must report starting=true, active=false.
		code, sb := callJSON(h, "GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
		if code != 200 || sb["antipot"] != true || sb["starting"] != true || sb["active"] != false {
			t.Fatalf("while starting: got HTTP %d %v, want antipot=true starting=true active=false", code, sb)
		}

		close(release)
		wg.Wait()

		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 sandbox factory call across concurrent callers, got %d", got)
		}
		code, sb = callJSON(h, "GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
		if code != 200 || sb["active"] != true || sb["starting"] != false {
			t.Fatalf("after start: got HTTP %d %v, want active=true starting=false", code, sb)
		}
	})

	t.Run("mid-flight disable cleans up without storing orphan", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(m *Manager, id string)
		}{
			{
				name: "antipot flipped false mid-flight",
				mutate: func(m *Manager, id string) {
					_ = m.UpdateTask(id, "", "target http://127.0.0.1:18080/", "check", "", 0, nil, false)
				},
			},
			{
				name: "task entered terminal failed mid-flight",
				mutate: func(m *Manager, id string) {
					_ = m.SetTaskStatus(id, "failed")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				entered := make(chan struct{})
				release := make(chan struct{})
				var scratchDir string

				stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
					scratchDir = cfg.ScratchDir
					close(entered)
					<-release
					return &DockerSandbox{
						workdir: cfg.ScratchDir,
						image:   cfg.Image,
						sealed:  cfg.Sealed,
						started: time.Now(),
					}, nil
				})

				_, m, e, _ := newTestServerNoPG(t)
				tk := &Task{ID: "302", Description: "target http://127.0.0.1:18080/", Goal: "check", AntiPot: true, notify: make(chan struct{}, 1)}
				m.tasks[tk.ID] = tk

				done := make(chan error, 1)
				go func() {
					done <- e.ensureSandbox(context.Background(), tk)
				}()

				<-entered
				tc.mutate(m, tk.ID)
				close(release)

				if err := <-done; err != nil {
					t.Fatalf("ensureSandbox returned unexpected error: %v", err)
				}
				if _, _, _, _, _, active := e.SandboxStatus(tk.ID); active {
					t.Fatalf("expected no sandbox stored after %s", tc.name)
				}
				if e.SandboxStarting(tk.ID) {
					t.Fatalf("expected SandboxStarting cleared after %s", tc.name)
				}
				if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
					t.Fatalf("expected scratch dir %q removed on mid-flight abort, stat err=%v", scratchDir, err)
				}
			})
		}
	})
}

// TestEnsureSandboxPerTaskIsolation verifies that slow sandbox startup on task A
// does not block sandbox reaping or creation on an unrelated task B.
func TestEnsureSandboxPerTaskIsolation(t *testing.T) {
	aEntered := make(chan struct{})
	aRelease := make(chan struct{})
	aDone := make(chan struct{})

	stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
		if cfg.TaskID == "401" {
			close(aEntered)
			<-aRelease
		}
		return &DockerSandbox{
			workdir: cfg.ScratchDir,
			image:   cfg.Image,
			sealed:  cfg.Sealed,
			started: time.Now(),
		}, nil
	})
	t.Cleanup(func() {
		select {
		case <-aRelease:
		default:
			close(aRelease)
		}
		<-aDone
	})

	_, m, e, _ := newTestServerNoPG(t)
	taskA := &Task{ID: "401", Description: "target http://127.0.0.1:18080/", Goal: "a", AntiPot: true}
	taskB := &Task{ID: "402", Description: "target http://127.0.0.1:18081/", Goal: "b", AntiPot: true}
	m.tasks[taskA.ID] = taskA
	m.tasks[taskB.ID] = taskB

	go func() {
		defer close(aDone)
		_ = e.ensureSandbox(context.Background(), taskA)
	}()
	<-aEntered

	// Task B must complete ensureSandbox + reapSandbox immediately while Task A is blocked.
	bDone := make(chan error, 1)
	go func() {
		if err := e.ensureSandbox(context.Background(), taskB); err != nil {
			bDone <- err
			return
		}
		e.reapSandbox(taskB.ID)
		bDone <- nil
	}()
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("task B failed while task A blocked: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("task B sandbox lifecycle was blocked by unrelated task A")
	}
	close(aRelease)
	<-aDone
}

// TestEditTaskAndResumeConcurrentNoTOCTOU stresses concurrent editTask(antipot=false)
// vs control(resume) on the same paused anti-pot task under -race, verifying the
// per-task lifecycle lock prevents TOCTOU drift between Task.AntiPot and active sandbox.
func TestEditTaskAndResumeConcurrentNoTOCTOU(t *testing.T) {
	stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
		time.Sleep(5 * time.Millisecond)
		return &DockerSandbox{
			workdir: cfg.ScratchDir,
			image:   cfg.Image,
			targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
			sealed:  cfg.Sealed,
			started: time.Now(),
		}, nil
	})

	s, m, e, h := newTestServerNoPG(t)
	tk := &Task{
		ID:          "501",
		Description: "target http://127.0.0.1:18080/",
		Goal:        "check",
		AntiPot:     true,
		Paused:      true,
		notify:      make(chan struct{}, 1),
	}
	m.tasks[tk.ID] = tk
	e.started.Store(tk.ID, true)
	e.Pause(tk.ID)

	for iter := 0; iter < 15; iter++ {
		// Reset to paused + antipot=true with live sandbox.
		s.pauseTask(tk.ID)
		_ = m.UpdateTask(tk.ID, "iter", tk.Description, tk.Goal, "", 0, nil, true)
		if err := e.ensureSandbox(context.Background(), tk); err != nil {
			t.Fatalf("iter %d ensureSandbox: %v", iter, err)
		}

		var wg sync.WaitGroup
		wg.Add(2)
		var editCode, resumeCode int
		go func() {
			defer wg.Done()
			editCode, _ = callJSON(h, "PATCH", "/api/tasks/"+tk.ID, map[string]any{
				"name":        "iter",
				"description": tk.Description,
				"goal":        tk.Goal,
				"antipot":     false,
			})
		}()
		go func() {
			defer wg.Done()
			resumeCode, _ = callJSON(h, "POST", "/api/tasks/"+tk.ID+"/control", map[string]any{
				"action": "resume",
			})
		}()
		wg.Wait()

		if resumeCode != 200 {
			t.Fatalf("iter %d: resume HTTP %d, want 200", iter, resumeCode)
		}
		_, _, _, _, _, active := e.SandboxStatus(tk.ID)
		antiPot := m.TaskAntiPot(tk.ID)
		switch editCode {
		case 400:
			// Resume won the lock first: task is now running with antipot=true and active sandbox.
			if !antiPot || !active {
				t.Fatalf("iter %d (resume first -> edit 400): want antipot=true active=true, got antipot=%v active=%v",
					iter, antiPot, active)
			}
		case 200:
			// Edit won the lock first: task turned antipot=false, reaped sandbox, then resumed unboxed.
			if antiPot || active {
				t.Fatalf("iter %d (edit first -> edit 200): want antipot=false active=false, got antipot=%v active=%v",
					iter, antiPot, active)
			}
		default:
			t.Fatalf("iter %d: unexpected edit HTTP %d", iter, editCode)
		}
	}
}

// TestResumeSandboxFailureMarksFailed verifies without PostgreSQL that if sandbox
// creation fails on resume after paused false->true edit, control returns status="failed",
// clears paused flags, and never leaves a sandbox active or runs unsealed.
func TestResumeSandboxFailureMarksFailed(t *testing.T) {
	stubSandboxFactory(t, func(_ context.Context, _ SandboxConfig) (*DockerSandbox, error) {
		return nil, errors.New("docker daemon unavailable")
	})

	_, m, e, h := newTestServerNoPG(t)
	tk := &Task{
		ID:          "601",
		Description: "target http://127.0.0.1:18080/",
		Goal:        "check",
		AntiPot:     false,
		Paused:      true,
		notify:      make(chan struct{}, 1),
	}
	m.tasks[tk.ID] = tk
	e.started.Store(tk.ID, true)
	e.Pause(tk.ID)

	code, out := callJSON(h, "PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "fail-resume",
		"description": tk.Description,
		"goal":        tk.Goal,
		"antipot":     true,
	})
	if code != 200 {
		t.Fatalf("paused false->true: HTTP %d (%v)", code, out)
	}

	code, out = callJSON(h, "POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "resume"})
	if code != 200 {
		t.Fatalf("resume on sandbox failure: HTTP %d (%v)", code, out)
	}
	if out["status"] != "failed" || out["paused"] != false {
		t.Fatalf("resume response = %v, want status=failed paused=false", out)
	}
	if st := m.TaskStatus(tk.ID); st != "failed" {
		t.Fatalf("TaskStatus = %q, want failed", st)
	}
	if m.TaskPaused(tk.ID) || e.IsPaused(tk.ID) {
		t.Fatalf("expected paused cleared on failed task: manager=%v engine=%v", m.TaskPaused(tk.ID), e.IsPaused(tk.ID))
	}
	if _, _, _, _, _, active := e.SandboxStatus(tk.ID); active {
		t.Fatalf("expected inactive sandbox after startup failure")
	}
}

// TestEditTaskAntiPotLifecyclePG exercises the full HTTP API + PostgreSQL lifecycle:
//   - running task rejects antipot toggle (false->true and true->false) with 400
//   - running task still allows editing other fields when antipot is unchanged or omitted
//   - paused task allows toggling antipot; false->true activates sandbox on resume,
//     true->false immediately reaps any existing sandbox and stays unboxed on resume
//   - paused false->true fails safely (status=failed, active=false) if sandbox creation errors
func TestEditTaskAntiPotLifecyclePG(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()

	var failSandbox bool
	stubSandboxFactory(t, func(_ context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
		if failSandbox {
			return nil, errors.New("docker daemon unavailable")
		}
		return &DockerSandbox{
			workdir: cfg.ScratchDir,
			image:   cfg.Image,
			targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
			sealed:  cfg.Sealed,
			started: time.Now(),
		}, nil
	})

	td := t.TempDir()
	s := New(context.Background(), m, td, td)
	// Make engine report Ready without hitting any external LLM.
	s.engine.UseLLM(&agent.Planner{}, &agent.Worker{})
	h := s.Handler()

	u, err := m.pg.CreateRBACUser("antipot-edit-test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteRBACUser(u.ID)
	tok, err := signJWT(s.jwtKey, u.ID, u.Username)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// Create task directly via Manager so no async planner LLM call is triggered.
	tk, err := m.CreateTask("orig", "target http://127.0.0.1:18080/", "check target", "", nil, 0, false)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	defer func() {
		s.engine.reapSandbox(tk.ID)
		_ = m.DeleteTask(tk.ID)
	}()
	// Simulate running state (loops started, LLM ready, not paused).
	s.engine.started.Store(tk.ID, true)

	// 1. Running task: toggling antipot false -> true must be rejected with 400.
	code, out := do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "orig",
		"description": tk.Description,
		"goal":        tk.Goal,
		"antipot":     true,
	})
	if code != 400 {
		t.Fatalf("running false->true: HTTP %d (%v), want 400", code, out)
	}
	if m.TaskAntiPot(tk.ID) {
		t.Fatalf("antipot unexpectedly flipped to true after 400")
	}

	// 2. Running task: editing name/description while keeping antipot unchanged succeeds (200).
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "renamed-while-running",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
		"antipot":     false,
	})
	if code != 200 {
		t.Fatalf("running unchanged antipot edit: HTTP %d (%v), want 200", code, out)
	}

	// 3. Pause -> edit(antipot: false -> true) succeeds (200); resume brings up sandbox.
	code, _ = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "pause"})
	if code != 200 {
		t.Fatalf("pause: HTTP %d", code)
	}
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "renamed-while-running",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
		"antipot":     true,
	})
	if code != 200 {
		t.Fatalf("paused false->true: HTTP %d (%v), want 200", code, out)
	}
	code, out = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "resume"})
	if code != 200 {
		t.Fatalf("resume after false->true: HTTP %d (%v)", code, out)
	}
	code, sb := do("GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
	if code != 200 || sb["antipot"] != true || sb["active"] != true || sb["sealed"] != true {
		t.Fatalf("expected active sealed sandbox after pause->edit(true)->resume, got HTTP %d %v", code, sb)
	}

	// 4. Running task with antipot=true:
	//    - omitting antipot in PATCH preserves true and returns 200
	//    - explicitly setting antipot=false returns 400 and keeps sandbox active
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "keep-antipot-true",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
	})
	if code != 200 || !m.TaskAntiPot(tk.ID) {
		t.Fatalf("running partial PATCH omitting antipot: HTTP %d (%v), antipot=%v", code, out, m.TaskAntiPot(tk.ID))
	}
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "keep-antipot-true",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
		"antipot":     false,
	})
	if code != 400 || !m.TaskAntiPot(tk.ID) {
		t.Fatalf("running true->false: HTTP %d (%v), antipot=%v, want 400/true", code, out, m.TaskAntiPot(tk.ID))
	}

	// 5. Pause -> edit(antipot: true -> false) succeeds (200) and immediately reaps sandbox.
	code, _ = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "pause"})
	if code != 200 {
		t.Fatalf("second pause: HTTP %d", code)
	}
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "turned-off-paused",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
		"antipot":     false,
	})
	if code != 200 {
		t.Fatalf("paused true->false: HTTP %d (%v), want 200", code, out)
	}
	code, sb = do("GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
	if code != 200 || sb["antipot"] != false || sb["active"] != false {
		t.Fatalf("expected sandbox immediately reaped after paused true->false, got HTTP %d %v", code, sb)
	}
	code, _ = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "resume"})
	if code != 200 {
		t.Fatalf("resume after true->false: HTTP %d", code)
	}
	code, sb = do("GET", "/api/tasks/"+tk.ID+"/sandbox", nil)
	if code != 200 || sb["antipot"] != false || sb["active"] != false {
		t.Fatalf("expected inactive sandbox after resume with antipot=false, got HTTP %d %v", code, sb)
	}

	// 6. Pause -> edit(antipot: false -> true) -> resume with Docker error: fails task instead of bare-running.
	code, _ = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "pause"})
	if code != 200 {
		t.Fatalf("third pause: HTTP %d", code)
	}
	code, out = do("PATCH", "/api/tasks/"+tk.ID, map[string]any{
		"name":        "fail-on-resume",
		"description": "updated http://127.0.0.1:18080/",
		"goal":        tk.Goal,
		"antipot":     true,
	})
	if code != 200 {
		t.Fatalf("paused false->true before fail check: HTTP %d (%v)", code, out)
	}
	failSandbox = true
	code, out = do("POST", "/api/tasks/"+tk.ID+"/control", map[string]any{"action": "resume"})
	if code != 200 {
		t.Fatalf("resume on sandbox failure: HTTP %d (%v)", code, out)
	}
	if out["status"] != "failed" || out["paused"] != false {
		t.Fatalf("resume failure response = %v, want status=failed paused=false", out)
	}
	if st := m.TaskStatus(tk.ID); st != "failed" {
		t.Fatalf("expected task status 'failed' when sandbox creation fails on resume, got %q", st)
	}
	if m.TaskPaused(tk.ID) || s.engine.IsPaused(tk.ID) {
		t.Fatalf("expected paused flag cleared on terminal failed status")
	}
	if _, sb = do("GET", "/api/tasks/"+tk.ID+"/sandbox", nil); sb["active"] != false {
		t.Fatalf("expected inactive sandbox on failure, got %v", sb)
	}
}
