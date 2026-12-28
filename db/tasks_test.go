package db

import (
	"testing"
	"time"
)

func TestTaskLifecycleAndDeleteCascade(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	tk, err := d.CreateTask("迁移测试", "迁移测试", "目标X", "", nil, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	// populate the exploration subgraph
	es := d.Exploration(tk.ExplorationID)
	if _, err := es.AddIntent(map[string]any{"summary": "x"}, 5, nil, "planner"); err != nil {
		t.Fatal(err)
	}

	// pause + status
	if _, err := d.SetPaused(tk.ID, true); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetTask(tk.ID)
	if err != nil || got == nil || !got.Paused {
		t.Fatalf("paused not persisted: %+v err=%v", got, err)
	}

	// list contains it
	list, _ := d.ListTasks()
	found := false
	for _, x := range list {
		if x.ID == tk.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("task not in list")
	}

	// delete cascades exploration subgraph
	if err := d.DeleteTask(tk.ID); err != nil {
		t.Fatal(err)
	}
	if g, _ := d.GetTask(tk.ID); g != nil {
		t.Fatalf("task should be gone")
	}
	var nodes int
	d.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, tk.ExplorationID).Scan(&nodes)
	if nodes != 0 {
		t.Fatalf("exploration nodes should be cascade-deleted, got %d", nodes)
	}
	var exps int
	d.QueryRow(`SELECT count(*) FROM explorations WHERE id=$1`, tk.ExplorationID).Scan(&exps)
	if exps != 0 {
		t.Fatalf("exploration should be deleted, got %d", exps)
	}
}

// 暂停期间冻结超时：恢复时 deadline_at 顺延暂停时长、清空 paused_at，重复恢复不再顺延。
func TestPauseFreezesDeadline(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	tk, err := d.CreateTask("暂停冻结计时测试", "暂停冻结计时测试", "目标X", "", nil, 600, false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(tk.ID)
	dl0, err := d.StampFirstRun(tk.ID, 600)
	if err != nil || dl0 == nil {
		t.Fatalf("stamp first run: dl=%v err=%v", dl0, err)
	}
	if _, err := d.SetPaused(tk.ID, true); err != nil {
		t.Fatal(err)
	}
	// 模拟已暂停 120 秒（不真等）
	if _, err := d.Exec(`UPDATE tasks SET paused_at = paused_at - interval '120 seconds' WHERE id=$1`, tk.ID); err != nil {
		t.Fatal(err)
	}
	dl1, err := d.SetPaused(tk.ID, false)
	if err != nil || dl1 == nil {
		t.Fatalf("resume: dl=%v err=%v", dl1, err)
	}
	if ext := dl1.Sub(*dl0); ext < 119*time.Second || ext > 125*time.Second {
		t.Fatalf("deadline should be pushed back ~120s, got %v", ext)
	}
	var pausedAt *time.Time
	if err := d.QueryRow(`SELECT paused_at FROM tasks WHERE id=$1`, tk.ID).Scan(&pausedAt); err != nil || pausedAt != nil {
		t.Fatalf("paused_at should be cleared, got %v err=%v", pausedAt, err)
	}
	dl2, err := d.SetPaused(tk.ID, false) // 再次恢复：不应再顺延
	if err != nil || dl2 == nil || !dl2.Equal(*dl1) {
		t.Fatalf("repeated resume must not extend again: %v vs %v err=%v", dl2, dl1, err)
	}
}
