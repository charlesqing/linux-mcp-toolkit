package sshx

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// promptRe must match shell prompts at the end of the *last non-empty line*
// and must not match mid-output text that merely ends in "> " followed by a
// newline (the Python original's false positive).
func TestPromptReMatchesPrompts(t *testing.T) {
	cases := []string{
		"[root@bogon tmp]# ",
		"root@bogon:~$ ",
		"user@host ~> ",
		"sh-4.4#",
	}
	for _, c := range cases {
		if !promptRe.MatchString(c) {
			t.Errorf("promptRe should match %q", c)
		}
	}
}

func TestPromptReRejectsNonPrompts(t *testing.T) {
	cases := []string{
		"continue? [y/N] no\n",       // answer line, not a prompt
		"PS1='nope'",                 // ordinary output ending in quote
		"error: line1\nline2 text\n", // trailing newline after text
	}
	for _, c := range cases {
		trimmed := trimTrailingWS([]byte(c))
		if promptRe.Match(trimmed) {
			// "no\n" ends with "no" — no prompt char, must not match.
			t.Errorf("promptRe should NOT match %q", c)
		}
	}
}

func TestTrimTrailingWS(t *testing.T) {
	if got := string(trimTrailingWS([]byte("abc\r\n \t"))); got != "abc" {
		t.Errorf("trimTrailingWS = %q", got)
	}
	if got := string(trimTrailingWS([]byte(""))); got != "" {
		t.Errorf("trimTrailingWS empty = %q", got)
	}
}

// ReadNewOutput used to reset its accumulator on every polling tick, losing
// any output that arrived before the final tick. Verify chunks across ticks
// are all returned.
func TestReadNewOutputAccumulates(t *testing.T) {
	s := &ShellSession{}
	chunks := []string{"first\n", "second\n", "third\n"}
	go func() {
		for _, c := range chunks {
			time.Sleep(100 * time.Millisecond)
			s.appendOutput([]byte(c))
		}
	}()
	got := s.ReadNewOutput(450 * time.Millisecond)
	for _, c := range chunks {
		if !strings.Contains(got, c) {
			t.Errorf("ReadNewOutput lost %q; got %q", c, got)
		}
	}
	if again := s.ReadNewOutput(200 * time.Millisecond); again != "" {
		t.Errorf("second read should be empty, got %q", again)
	}
}

func TestShellBufferBoundedAndRuneSafe(t *testing.T) {
	s := &ShellSession{}
	// Each repetition is 4 bytes (3-byte rune + newline); total > maxShellBuf.
	chunk := "中\n"
	s.appendOutput([]byte(strings.Repeat(chunk, maxShellBuf/4+100)))
	if len(s.buf) > maxShellBuf {
		t.Fatalf("buffer grew unbounded: %d > %d", len(s.buf), maxShellBuf)
	}
	if s.base != s.total-int64(len(s.buf)) {
		t.Fatalf("base/total out of sync: base=%d total=%d len=%d", s.base, s.total, len(s.buf))
	}
	if !utf8.Valid(s.buf) {
		t.Fatal("buffer split a UTF-8 rune on eviction")
	}
	out, evicted := s.snapshotFrom(0)
	if !evicted || len(out) == 0 || !utf8.Valid(out) {
		t.Fatalf("snapshotFrom(0): len=%d evicted=%v valid=%v", len(out), evicted, utf8.Valid(out))
	}
}

func TestValidUTF8Prefix(t *testing.T) {
	full := []byte("中文ok")
	for cut := 1; cut < len(full); cut++ {
		got := string(ValidUTF8Prefix(full[:cut]))
		if strings.ContainsRune(got, utf8.RuneError) {
			t.Errorf("cut=%d produced replacement rune: %q", cut, got)
		}
	}
	if got := string(ValidUTF8Prefix(full)); got != "中文ok" {
		t.Errorf("valid string changed: %q", got)
	}
}

func TestManagerKeyIPv6(t *testing.T) {
	m := NewManager()
	if got := m.key("::1", 22); got != "[::1]:22" {
		t.Errorf("IPv6 key = %q", got)
	}
	if got := m.key("192.168.0.123", 2222); got != "192.168.0.123:2222" {
		t.Errorf("IPv4 key = %q", got)
	}
}
