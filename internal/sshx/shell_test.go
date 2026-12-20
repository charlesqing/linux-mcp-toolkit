package sshx

import "testing"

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
