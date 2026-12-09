package server

import "testing"

func TestDeriveTaskListStateDistinguishesRunningIdleAndStalled(t *testing.T) {
	now := int64(1_800_000_000)
	cases := []struct {
		name      string
		persisted string
		paused    bool
		loops     bool
		inFlight  int
		open      int
		running   int
		last      int64
		want      taskListState
	}{
		{
			name:  "planner or worker actually executing",
			loops: true, inFlight: 1, open: 3, last: now - 600,
			want: taskListState{status: "running", mode: "exploring"},
		},
		{
			name:  "claimed worker intent counts as active",
			loops: true, running: 1, last: now - 600,
			want: taskListState{status: "running", mode: "exploring"},
		},
		{
			name:  "loop exists but no work is running",
			loops: true, open: 0, last: now - 10,
			want: taskListState{status: "created", mode: "idle"},
		},
		{
			name:  "pending work with stale heartbeat",
			loops: true, open: 2, last: now - 301,
			want: taskListState{status: "stalled", mode: "stalled", stalled: true},
		},
		{
			name:  "user paused wins over stale heartbeat",
			loops: true, paused: true, open: 2, last: now - 1000,
			want: taskListState{status: "paused", mode: "paused"},
		},
		{
			name:      "terminal state wins over runtime signals",
			persisted: "done", loops: true, inFlight: 1, open: 1,
			want: taskListState{status: "done", mode: "idle"},
		},
		{
			name:  "unconfigured scheduler is not called stalled",
			loops: false, open: 5, last: now - 900,
			want: taskListState{status: "created", mode: "idle"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveTaskListState(tc.persisted, tc.paused, tc.loops, tc.inFlight, tc.open, tc.running, tc.last, now)
			if got != tc.want {
				t.Fatalf("got %+v want %+v", got, tc.want)
			}
		})
	}
}
