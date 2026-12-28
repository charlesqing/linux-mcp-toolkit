package sshx

import (
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// maxShellBuf caps the retained interactive output at 1 MiB so a long-running
// session cannot grow without bound. Older bytes are dropped in whole-rune
// increments; consumers whose cursor falls behind the retained window see the
// newest output instead of stale data.
const maxShellBuf = 1 << 20

// ShellSession is a persistent interactive shell on a remote host. Output is
// collected by background readers into a bounded ring-style buffer with a
// monotonic byte position; callers read everything appended since their last
// cursor.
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

	opMu     sync.Mutex // serialises command/input/output calls on one session
	mu       sync.Mutex // guards buf, base, total, cursor, lastData, closed
	buf      []byte
	base     int64 // global offset of buf[0]
	total    int64 // global offset of the next byte to be appended
	cursor   int64 // global offset consumed by ReadNewOutput
	lastData time.Time
	closed   bool
	created  time.Time
}

var promptRe = regexp.MustCompile(`(?:^|[\r\n])[^\r\n]{0,120}[$#>][ \t]*$`)

// OpenShell dials, requests a PTY and starts a login shell.
func OpenShell(host string, port int, auth Auth) (*ShellSession, error) {
	client, err := Dial(host, port, auth)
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

	// Drain both streams concurrently: MultiReader would wait for EOF on
	// stdout before ever delivering stderr.
	var readers sync.WaitGroup
	readers.Add(2)
	for _, r := range []io.Reader{stdout, stderr} {
		go func(r io.Reader) {
			defer readers.Done()
			tmp := make([]byte, 4096)
			for {
				n, err := r.Read(tmp)
				if n > 0 {
					s.appendOutput(tmp[:n])
				}
				if err != nil {
					return
				}
			}
		}(r)
	}

	if err := sess.Shell(); err != nil {
		sess.Close()
		client.Close()
		return nil, fmt.Errorf("start shell: %w", err)
	}
	// Let the banner + first prompt arrive before the first command.
	time.Sleep(800 * time.Millisecond)
	return s, nil
}

// appendOutput stores newly arrived bytes, discarding the oldest whole runes
// once the buffer reaches maxShellBuf.
func (s *ShellSession) appendOutput(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.buf = append(s.buf, p...)
	s.total += int64(len(p))
	s.lastData = time.Now()
	if len(s.buf) > maxShellBuf {
		drop := len(s.buf) - maxShellBuf
		// Never split a multi-byte UTF-8 rune.
		for drop < len(s.buf) && !utf8.RuneStart(s.buf[drop]) && drop < maxShellBuf+utf8.UTFMax {
			drop++
		}
		s.buf = append([]byte(nil), s.buf[drop:]...)
	}
	s.base = s.total - int64(len(s.buf))
}

// snapshotFrom returns all retained output from global offset pos onward,
// plus whether some earlier bytes were already evicted from the buffer.
func (s *ShellSession) snapshotFrom(pos int64) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	evicted := pos < s.base
	if pos < s.base {
		pos = s.base
	}
	off := pos - s.base
	return append([]byte(nil), s.buf[off:]...), evicted
}

func (s *ShellSession) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// ExecuteCommand sends a command to the shell and waits for the prompt or a
// quiet period, whichever comes first. Returns output produced by the command.
func (s *ShellSession) ExecuteCommand(command string, timeout time.Duration) (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", fmt.Errorf("session closed")
	}
	start := s.total // only output after the command is sent is returned
	s.mu.Unlock()

	if _, err := s.stdin.Write([]byte(command + "\n")); err != nil {
		return "", fmt.Errorf("send command: %w", err)
	}

	deadline := time.Now().Add(timeout)
	var since []byte
	for {
		time.Sleep(150 * time.Millisecond)
		var evicted bool
		since, evicted = s.snapshotFrom(start)
		if evicted {
			since = append([]byte("[output truncated: buffer limit reached]\n"), since...)
		}
		s.mu.Lock()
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
	// Command output has been consumed; keep ReadNewOutput aligned so it does
	// not replay the same command result.
	s.mu.Lock()
	if s.cursor < s.total {
		s.cursor = s.total
	}
	s.mu.Unlock()
	return string(ValidUTF8Prefix(since)), nil
}

// SendInput writes raw input plus a newline to the shell and returns
// immediately; read the response with ReadNewOutput.
func (s *ShellSession) SendInput(input string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return fmt.Errorf("session closed")
	}
	if _, err := s.stdin.Write([]byte(input + "\n")); err != nil {
		return fmt.Errorf("send input: %w", err)
	}
	return nil
}

// ReadNewOutput waits up to duration for fresh output and consumes it. Unlike
// a per-iteration overwrite, output arriving across multiple ticks is
// accumulated until the deadline.
func (s *ShellSession) ReadNewOutput(duration time.Duration) string {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	start := s.cursor
	s.mu.Unlock()

	deadline := time.Now().Add(duration)
	for {
		time.Sleep(150 * time.Millisecond)
		s.mu.Lock()
		s.cursor = s.total
		s.mu.Unlock()
		if time.Now().After(deadline) {
			break
		}
	}

	s.mu.Lock()
	if s.cursor < s.total {
		s.cursor = s.total
	}
	s.mu.Unlock()
	out, evicted := s.snapshotFrom(start)
	if evicted {
		out = append([]byte("[output truncated: buffer limit reached]\n"), out...)
	}
	return string(ValidUTF8Prefix(out))
}

// Connected reports whether the transport is still usable.
func (s *ShellSession) Connected() bool {
	return !s.isClosed()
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

// ValidUTF8Prefix returns the longest prefix of b that is valid UTF-8,
// dropping trailing bytes of a partial rune caused by a byte-limit cut.
func ValidUTF8Prefix(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	for n := 1; n <= utf8.UTFMax && n <= len(b); n++ {
		if !utf8.RuneStart(b[len(b)-n]) {
			continue
		}
		if cand := b[:len(b)-n]; utf8.Valid(cand) {
			return cand
		}
	}
	return b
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
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// Get returns a live session for the key, or nil.
func (m *Manager) Get(host string, port int) *ShellSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.key(host, port)
	s := m.sessions[k]
	if s == nil {
		return nil
	}
	if !s.Connected() {
		s.Close()
		delete(m.sessions, k)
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
