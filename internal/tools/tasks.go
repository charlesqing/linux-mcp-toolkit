package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
)

const (
	maxTaskOutput = 4 << 20          // 4 MiB cap per background task
	taskRetention = 30 * time.Minute // keep finished tasks this long
	maxTaskSecs   = 7200             // 2 hours hard ceiling
)

// TaskManager tracks detached background commands started by execute_command.
// Tasks live in process memory: a server restart terminates them.
type TaskManager struct {
	mu    sync.Mutex
	seq   uint64
	tasks map[string]*backgroundTask
}

type backgroundTask struct {
	ID       string
	Command  string
	Host     string
	Status   string // running, succeeded, failed, stopped
	ExitCode int
	Err      string
	Started  time.Time
	Finished time.Time

	mu        sync.Mutex
	out       []byte
	truncated bool
	done      chan struct{}
	cancel    context.CancelFunc
}

func NewTaskManager() *TaskManager {
	return &TaskManager{tasks: make(map[string]*backgroundTask)}
}

// Start launches a detached command that survives the calling MCP request.
func (m *TaskManager) Start(rcfg config.Config, command string, limit time.Duration) *backgroundTask {
	m.mu.Lock()
	m.pruneLocked()
	m.seq++
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	id := fmt.Sprintf("task-%s-%d", hex.EncodeToString(rnd[:]), m.seq)
	t := &backgroundTask{
		ID:      id,
		Command: command,
		Host:    fmt.Sprintf("%s:%d", rcfg.Host, rcfg.Port),
		Status:  "running",
		Started: time.Now(),
		done:    make(chan struct{}),
	}
	m.tasks[id] = t
	m.mu.Unlock()

	cctx, cancel := context.WithTimeout(context.Background(), limit)
	t.cancel = cancel
	go func() {
		defer cancel()
		defer close(t.done)
		t.run(cctx, rcfg, command)
	}()
	return t
}

func (t *backgroundTask) run(ctx context.Context, rcfg config.Config, command string) {
	client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
	if err != nil {
		t.finish("failed", -1, err.Error())
		return
	}
	defer client.Close()

	appendOut := func(p []byte) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if len(t.out) >= maxTaskOutput {
			t.truncated = true
			return
		}
		room := maxTaskOutput - len(t.out)
		if len(p) > room {
			p = p[:room]
			t.truncated = true
		}
		t.out = append(t.out, p...)
	}

	res, err := sshx.RunWithWriters(ctx, client, command, chunkWriter(appendOut), chunkWriter(appendOut))
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			t.finish("failed", res.ExitCode, fmt.Sprintf("task exceeded %v limit", ctx.Err()))
			return
		}
		status := "failed"
		if ctx.Err() == context.Canceled {
			status = "stopped"
		}
		t.finish(status, res.ExitCode, err.Error())
		return
	}
	t.finish("succeeded", res.ExitCode, "")
}

func (t *backgroundTask) finish(status string, exit int, errMsg string) {
	t.mu.Lock()
	t.Status = status
	t.ExitCode = exit
	t.Err = errMsg
	t.Finished = time.Now()
	t.mu.Unlock()
}

// chunkWriter adapts an append callback to io.Writer.
type chunkWriter func([]byte)

func (w chunkWriter) Write(p []byte) (int, error) {
	w(p)
	return len(p), nil
}

type taskSnapshot struct {
	ID        string
	Host      string
	Command   string
	Status    string
	ExitCode  int
	Err       string
	Output    string
	NextOff   int64
	Total     int64
	Truncated bool
}

// Snapshot returns a task's status and output starting at offset.
func (m *TaskManager) Snapshot(id string, offset, maxBytes int64) (taskSnapshot, bool) {
	m.mu.Lock()
	t := m.tasks[id]
	m.mu.Unlock()
	if t == nil {
		return taskSnapshot{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	total := int64(len(t.out))
	if offset < 0 {
		offset = 0
	}
	if maxBytes < 1 {
		maxBytes = 3000
	}
	if maxBytes > 65536 {
		maxBytes = 65536
	}
	end := offset + maxBytes
	if end > total {
		end = total
	}
	if offset > total {
		offset = total
	}
	out := string(sshx.ValidUTF8Prefix(t.out[offset:end]))
	return taskSnapshot{
		ID:        t.ID,
		Host:      t.Host,
		Command:   t.Command,
		Status:    t.Status,
		ExitCode:  t.ExitCode,
		Err:       t.Err,
		Output:    out,
		NextOff:   end,
		Total:     total,
		Truncated: t.truncated,
	}, true
}

// Stop cancels a running task.
func (m *TaskManager) Stop(id string) bool {
	m.mu.Lock()
	t := m.tasks[id]
	m.mu.Unlock()
	if t == nil {
		return false
	}
	if t.cancel != nil {
		t.cancel()
	}
	<-t.done
	return true
}

// IDs lists all retained task IDs.
func (m *TaskManager) IDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.tasks))
	for id := range m.tasks {
		ids = append(ids, id)
	}
	return ids
}

func (m *TaskManager) pruneLocked() {
	cutoff := time.Now().Add(-taskRetention)
	for id, t := range m.tasks {
		t.mu.Lock()
		done := !t.Finished.IsZero() && t.Finished.Before(cutoff)
		t.mu.Unlock()
		if done {
			delete(m.tasks, id)
		}
	}
}
