// Package sshx wraps SSH connectivity: one-shot command execution, SFTP file
// access and persistent interactive shell sessions.
package sshx

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const dialTimeout = 10 * time.Second

// Dial opens an SSH connection with the given credentials (password, private
// key or both). Host keys are verified against known_hosts with TOFU for new
// hosts, or strictly when LMT_STRICT_HOST_KEY is enabled; a changed key is
// always rejected (see hostkey.go).
func Dial(host string, port int, auth Auth) (*ssh.Client, error) {
	methods, err := auth.methods()
	if err != nil {
		return nil, err
	}
	path, strict := hostKeySettings()
	cfg := &ssh.ClientConfig{
		User:            auth.Username,
		Auth:            methods,
		HostKeyCallback: verifierFor(path, strict).callback(),
		// Prefer ed25519 so verification matches the key ssh-keyscan and
		// OpenSSH normally record, even on hosts that also offer RSA/ECDSA.
		HostKeyAlgorithms: []string{
			ssh.KeyAlgoED25519,
			ssh.KeyAlgoECDSA256,
			ssh.KeyAlgoRSASHA512,
			ssh.KeyAlgoRSASHA256,
		},
		Timeout: dialTimeout,
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	return ssh.Dial("tcp", addr, cfg)
}

// ExecResult holds the outcome of one remote command.
type ExecResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Run executes a single command over an existing client and waits for it to
// finish, honouring ctx for cancellation/timeout (the session is torn down on
// deadline, which also signals the remote side).
func Run(ctx context.Context, client *ssh.Client, command string) (ExecResult, error) {
	session, err := client.NewSession()
	if err != nil {
		return ExecResult{}, err
	}
	defer session.Close()

	var stdout, stderr buf
	session.Stdout = &stdout
	session.Stderr = &stderr

	if err := session.Start(command); err != nil {
		return ExecResult{}, err
	}

	done := make(chan error, 1)
	go func() { done <- session.Wait() }()

	select {
	case err := <-done:
		res := ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
		if err == nil {
			res.ExitCode = 0
			return res, nil
		}
		if exitErr, ok := err.(*ssh.ExitError); ok {
			res.ExitCode = exitErr.ExitStatus()
			return res, nil
		}
		return res, err
	case <-ctx.Done():
		// Closing the session unblocks Wait and kills the remote command.
		session.Close()
		<-done
		return ExecResult{Stdout: stdout.String(), Stderr: stderr.String()},
			fmt.Errorf("command timed out: %w", ctx.Err())
	}
}

// buf is a concurrency-safe byte accumulator: stdout and stderr are written
// by separate goroutines inside x/crypto/ssh.
type buf struct {
	mu sync.Mutex
	b  []byte
}

func (w *buf) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.b = append(w.b, p...)
	w.mu.Unlock()
	return len(p), nil
}

func (w *buf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.b)
}

// ReadFile downloads a file via SFTP, capped at maxBytes to keep tool output
// bounded.
func ReadFile(client *ssh.Client, path string, maxBytes int64) (string, error) {
	sftp, err := sftp.NewClient(client)
	if err != nil {
		return "", err
	}
	defer sftp.Close()

	f, err := sftp.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// WriteFile uploads content via SFTP (truncate-then-write). Unlike the Python
// original's `echo '...' > path` trick this is binary-safe and immune to
// shell quoting / command injection through content or path.
func WriteFile(client *ssh.Client, path, content string) error {
	sftp, err := sftp.NewClient(client)
	if err != nil {
		return err
	}
	defer sftp.Close()

	f, err := sftp.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := f.Write([]byte(content)); err != nil {
		return err
	}
	return f.Close()
}

// FileExists stats a path via SFTP. Any stat error is reported as "not
// exists", matching the original `test -f && echo EXISTS` behaviour.
func FileExists(client *ssh.Client, path string) (bool, error) {
	sftp, err := sftp.NewClient(client)
	if err != nil {
		return false, err
	}
	defer sftp.Close()

	_, err = sftp.Stat(path)
	if err != nil {
		return false, nil
	}
	return true, nil
}
