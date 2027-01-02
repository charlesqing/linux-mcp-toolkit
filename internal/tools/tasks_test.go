package tools

import (
	"strings"
	"testing"
	"time"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
)

func TestParseFileMode(t *testing.T) {
	cases := []struct {
		in   string
		want uint32
		ok   bool
	}{
		{"", 0, true},
		{"0640", 0640, true},
		{"0755", 0755, true},
		{"600", 0600, true},
		{"0999", 0, false},
		{"rwx", 0, false},
		{"07777", 0, false},
	}
	for _, c := range cases {
		got, err := parseFileMode(c.in)
		if (err == nil) != c.ok {
			t.Errorf("parseFileMode(%q) ok=%v, want %v (err=%v)", c.in, err == nil, c.ok, err)
			continue
		}
		if c.ok && uint32(got.Perm()) != c.want {
			t.Errorf("parseFileMode(%q) = %04o, want %04o", c.in, got.Perm(), c.want)
		}
	}
}

func TestArgBoolAndTaskTimeout(t *testing.T) {
	if !argBool(map[string]any{"background": true}, "background") ||
		!argBool(map[string]any{"background": "true"}, "background") ||
		argBool(map[string]any{"background": "false"}, "background") ||
		argBool(nil, "background") {
		t.Error("argBool mismatch")
	}
	if got := taskTimeoutOf(map[string]any{"timeout": float64(99999)}, 1800); got != maxTaskSecs*time.Second {
		t.Errorf("taskTimeoutOf high = %v", got)
	}
	if got := taskTimeoutOf(map[string]any{}, 1800); got != 1800*time.Second {
		t.Errorf("taskTimeoutOf default = %v", got)
	}
}

func TestTaskManagerLifecycle(t *testing.T) {
	m := NewTaskManager()
	if ids := m.IDs(); len(ids) != 0 {
		t.Fatalf("fresh manager has tasks: %v", ids)
	}
	// Unreachable local port: task fails fast without hanging the caller.
	cfg := config.Config{Host: "127.0.0.1", Port: 1, Username: "root", Password: "x"}
	task := m.Start(cfg, "echo unreachable", 10*time.Second)
	if !strings.HasPrefix(task.ID, "task-") {
		t.Fatalf("unexpected task id: %s", task.ID)
	}
	select {
	case <-task.done:
	case <-time.After(5 * time.Second):
		t.Fatal("task did not terminate")
	}
	snap, ok := m.Snapshot(task.ID, 0, 3000)
	if !ok {
		t.Fatal("task not found")
	}
	if snap.Status != "failed" || snap.ExitCode != -1 || snap.Err == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if !m.Stop(task.ID) {
		t.Error("Stop should return true for a known task")
	}
	if _, ok := m.Snapshot("task-unknown", 0, 3000); ok {
		t.Error("unknown task should not be found")
	}
}

func TestTaskSnapshotIncrementalOutput(t *testing.T) {
	m := NewTaskManager()
	task := &backgroundTask{
		ID:     "task-test",
		Host:   "127.0.0.1:22",
		Status: "running",
		out:    []byte("0123456789"),
		done:   make(chan struct{}),
	}
	m.tasks[task.ID] = task
	snap, ok := m.Snapshot("task-test", 3, 4)
	if !ok || snap.Output != "3456" || snap.NextOff != 7 || snap.Total != 10 {
		t.Fatalf("snapshot = %+v, ok=%v", snap, ok)
	}
	snap, _ = m.Snapshot("task-test", 7, 4)
	if snap.Output != "789" || snap.NextOff != 10 {
		t.Fatalf("tail snapshot = %+v", snap)
	}
}
