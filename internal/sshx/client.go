// Package sshx wraps SSH connectivity: one-shot command execution, SFTP file
// access and persistent interactive shell sessions.
package sshx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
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
	var stdout, stderr buf
	res, err := RunWithWriters(ctx, client, command, &stdout, &stderr)
	res.Stdout = stdout.String()
	res.Stderr = stderr.String()
	return res, err
}

// RunWithWriters streams stdout and stderr to the supplied writers while the
// command runs, so long-running background tasks can be polled incrementally.
func RunWithWriters(ctx context.Context, client *ssh.Client, command string, stdout, stderr io.Writer) (ExecResult, error) {
	session, err := client.NewSession()
	if err != nil {
		return ExecResult{}, err
	}
	defer session.Close()

	session.Stdout = stdout
	session.Stderr = stderr

	if err := session.Start(command); err != nil {
		return ExecResult{}, err
	}

	done := make(chan error, 1)
	go func() { done <- session.Wait() }()

	select {
	case err := <-done:
		if err == nil {
			return ExecResult{ExitCode: 0}, nil
		}
		if exitErr, ok := err.(*ssh.ExitError); ok {
			return ExecResult{ExitCode: exitErr.ExitStatus()}, nil
		}
		return ExecResult{}, err
	case <-ctx.Done():
		// Closing the session unblocks Wait and kills the remote command.
		session.Close()
		<-done
		return ExecResult{}, fmt.Errorf("command timed out: %w", ctx.Err())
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
	data, err := ReadFileRange(client, path, 0, maxBytes)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// ReadFileRange downloads up to maxBytes starting at offset via SFTP.
func ReadFileRange(client *ssh.Client, path string, offset, maxBytes int64) ([]byte, error) {
	if offset < 0 {
		offset = 0
	}
	if maxBytes < 0 {
		maxBytes = 0
	}
	sc, err := sftp.NewClient(client)
	if err != nil {
		return nil, err
	}
	defer sc.Close()

	f, err := sc.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

// WriteOptions controls atomic SFTP writes.
type WriteOptions struct {
	Mode   os.FileMode // 0 leaves the server default (0644); set e.g. 0640 for .env, 0755 for binaries
	Backup bool        // rename an existing target to path+".bak" before replacing
}

// WriteFile uploads content via SFTP atomically. Kept for API compatibility.
func WriteFile(client *ssh.Client, path, content string) error {
	return WriteFileBytes(client, path, []byte(content), WriteOptions{})
}

// WriteFileBytes writes data to a temporary file in the target directory and
// atomically renames it over path. A dropped connection or partial write can
// never leave a truncated file at the destination.
func WriteFileBytes(client *ssh.Client, path string, data []byte, opts WriteOptions) error {
	sc, err := sftp.NewClient(client)
	if err != nil {
		return err
	}
	defer sc.Close()

	return writeAtomic(sc, path, opts, func(dst *sftp.File) error {
		_, err := dst.Write(data)
		return err
	})
}

// UploadLocalFile streams a local file to the remote path over SFTP without
// loading it into memory, then atomically replaces the destination. Use this
// for large binaries (e.g. 14 MB service executables).
func UploadLocalFile(client *ssh.Client, localPath, remotePath string, opts WriteOptions) (int64, error) {
	src, err := os.Open(localPath)
	if err != nil {
		return 0, err
	}
	defer src.Close()

	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	if info.IsDir() {
		return 0, fmt.Errorf("%q is a directory", localPath)
	}

	sc, err := sftp.NewClient(client)
	if err != nil {
		return 0, err
	}
	defer sc.Close()

	var written int64
	err = writeAtomic(sc, remotePath, opts, func(dst *sftp.File) error {
		n, err := io.Copy(dst, src)
		written = n
		return err
	})
	return written, err
}

// writeAtomic owns the temp-file lifecycle shared by WriteFileBytes and
// UploadLocalFile. PosixRename (not Rename) is used because OpenSSH's SFTP
// server rejects the draft Rename extension when the target already exists.
func writeAtomic(sc *sftp.Client, path string, opts WriteOptions, fill func(*sftp.File) error) error {
	tmp := tempPath(path)
	cleanup := func() { _ = sc.Remove(tmp) }

	if opts.Backup {
		if _, err := sc.Stat(path); err == nil {
			if err := sc.PosixRename(path, path+".bak"); err != nil {
				return fmt.Errorf("backup %s: %w", path, err)
			}
		}
	}

	f, err := sc.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	if opts.Mode != 0 {
		if err := f.Chmod(opts.Mode.Perm()); err != nil {
			_ = f.Close()
			cleanup()
			return err
		}
	}
	if err := fill(f); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := sc.PosixRename(tmp, path); err != nil {
		cleanup()
		return fmt.Errorf("atomic replace %s: %w", path, err)
	}
	return nil
}

// tempPath places the staging file in the same directory as the target so
// PosixRename stays on the same filesystem.
func tempPath(path string) string {
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return path + ".lmt-tmp-" + hex.EncodeToString(rnd[:])
}

// FileExists stats a path via SFTP. Any stat error is reported as "not
// exists", matching the original `test -f && echo EXISTS` behaviour.
func FileExists(client *ssh.Client, path string) (bool, error) {
	sc, err := sftp.NewClient(client)
	if err != nil {
		return false, err
	}
	defer sc.Close()

	_, err = sc.Stat(path)
	if err != nil {
		return false, nil
	}
	return true, nil
}
