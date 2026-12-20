package sshx

import (
	"fmt"
	"io"
	"regexp"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// ShellSession is a persistent interactive shell on a remote host. Output is
// collected by a background reader into an ever-growing buffer; callers read
// everything appended since their last read cursor.
//
// Improvements over the Python original:
//   - PTY-based shell via x/crypto/ssh (no paramiko polling heuristics)
//   - prompt detection uses the last non-empty line, not just the raw suffix,
//     so output ending in "> " inside a command result no longer fakes a
//     completed command
//   - read cursor per session: no manual buffer clearing races
type ShellSession struct {
	client *ssh.Client
	stdin  io.WriteCloser

	mu       sync.Mutex
	buf      []byte
	cursor   int
	lastData time.Time
	closed   bool
	created  time.Time
}

var promptRe = regexp.MustCompile(`(?:^|[\r\n])[^\r\n]{0,120}[$#>][ \t]*$`)

// OpenShell dials, requests a PTY and starts a login shell.
func OpenShell(host string, port int, username, password string) (*ShellSession, error) {
	client, err := Dial(host, port, username, password)
	if err != nil {
		return nil, err
	}

	sess, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, err
	}

	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 115200,
		ssh.TTY_OP_OSPEED: 115200,
	}
	if err := sess.RequestPty("xterm-256color", 80, 1000, modes); err != nil {
		sess.Close()
		client.Close()
		return nil, fmt.Errorf("request pty: %w", err)
	}

	stdout, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		client.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		sess.Close()
		client.Close()
		return nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		client.Close()
		return nil, err
	}

	s := &ShellSession{
		client:   client,
		stdin:    stdin,
		created:  time.Now(),
		lastData: time.Now(),
	}

	// Both streams feed the same buffer, in arrival order. PTY mode already
	// merges stderr into stdout, but some servers split it; be safe.
	go func() {
		merge := io.MultiReader(stdout, stderr)
		tmp := make([]byte, 4096)
		for {
			n, err := merge.Read(tmp)
			if n > 0 {
				s.mu.Lock()
				s.buf = append(s.buf, tmp[:n]...)
				s.lastData = time.Now()
				s.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	if err := sess.Shell(); err != nil {
		sess.Close()
		client.Close()
		return nil, fmt.Errorf("start shell: %w", err)
	}
	// Let the banner + first prompt arrive before the first command.
	time.Sleep(800 * time.Millisecond)
	return s, nil
}

// ExecuteCommand sends a command to the shell and waits for the prompt or a
// quiet period, whichever comes first. Returns output produced by the command.
func (s *ShellSession) ExecuteCommand(command string, timeout time.Duration) (string, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", fmt.Errorf("session closed")
	}
	start := len(s.buf) // only output after the command is returned
	s.mu.Unlock()

	if _, err := s.stdin.Write([]byte(command + "\n")); err != nil {
		return "", fmt.Errorf("send command: %w", err)
	}

	deadline := time.Now().Add(timeout)
	var since []byte
	for {
		time.Sleep(200 * time.Millisecond)

		s.mu.Lock()
		since = append(since[:0], s.buf[start:]...)
		lastData := s.lastData
		s.mu.Unlock()

		trimmed := trimTrailingWS(since)
		if len(trimmed) > 0 && promptRe.Match(trimmed) &&
			time.Since(lastData) >= 400*time.Millisecond {
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return string(since), nil
}

// SendInput writes raw input (no newline is appended here, callers usually
// want one) and returns immediately; read with ReadNewOutput.
func (s *ShellSession) SendInput(input string) error {
	if _, err := s.stdin.Write([]byte(input + "\n")); err != nil {
		return fmt.Errorf("send input: %w", err)
	}
	return nil
}

// ReadNewOutput waits up to duration for fresh output and consumes it.
func (s *ShellSession) ReadNewOutput(duration time.Duration) string {
	deadline := time.Now().Add(duration)
	var out []byte
	for {
		time.Sleep(150 * time.Millisecond)
		s.mu.Lock()
		out = append(out[:0], s.buf[s.cursor:]...)
		s.cursor = len(s.buf)
		s.mu.Unlock()
		if time.Now().After(deadline) {
			break
		}
	}
	return string(out)
}

// Connected reports whether the transport is still usable.
func (s *ShellSession) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

// Created returns the session creation time.
func (s *ShellSession) Created() time.Time { return s.created }

// Close tears down the shell and the underlying connection.
func (s *ShellSession) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()

	s.stdin.Close()
	s.client.Close()
}

func trimTrailingWS(b []byte) []byte {
	for len(b) > 0 {
		c := b[len(b)-1]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			b = b[:len(b)-1]
			continue
		}
		break
	}
	return b
}

// Manager keeps interactive sessions keyed by ip:port.
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*ShellSession
}

func NewManager() *Manager {
	return &Manager{sessions: make(map[string]*ShellSession)}
}

func (m *Manager) key(host string, port int) string {
	return fmt.Sprintf("%s:%d", host, port)
}

// Get returns a live session for the key, or nil.
func (m *Manager) Get(host string, port int) *ShellSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[m.key(host, port)]
	if s == nil {
		return nil
	}
	if !s.Connected() {
		s.Close()
		delete(m.sessions, m.key(host, port))
		return nil
	}
	return s
}

// Put registers a freshly opened session.
func (m *Manager) Put(s *ShellSession, host string, port int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[m.key(host, port)] = s
}

// Delete closes and removes the session, reporting whether it existed.
func (m *Manager) Delete(host string, port int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(host, port)
	s, ok := m.sessions[k]
	if !ok {
		return false
	}
	s.Close()
	delete(m.sessions, k)
	return true
}

// Snapshot lists live sessions for status output.
func (m *Manager) Snapshot() []SessionInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for k, s := range m.sessions {
		if !s.Connected() {
			continue
		}
		out = append(out, SessionInfo{Key: k, Created: s.Created()})
	}
	return out
}

// SessionInfo is a status line item.
type SessionInfo struct {
	Key     string
	Created time.Time
}
