package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// startTestSSHServer runs an in-process SSH + SFTP server rooted at a temp
// directory. It exercises the real x/crypto/ssh and pkg/sftp code paths.
func startTestSSHServer(t *testing.T) (string, int, Auth, string) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == "root" && string(pass) == "test-pass" {
				return nil, nil
			}
			return nil, fmt.Errorf("bad credentials")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveTestConn(conn, cfg, root)
		}
	}()

	t.Setenv("LMT_KNOWN_HOSTS", filepath.Join(t.TempDir(), "known_hosts"))
	t.Setenv("LMT_STRICT_HOST_KEY", "")
	addr := ln.Addr().(*net.TCPAddr)
	return "127.0.0.1", addr.Port, Auth{Username: "root", Password: "test-pass"}, root
}

func serveTestConn(conn net.Conn, cfg *ssh.ServerConfig, root string) {
	_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		if ch.ChannelType() != "session" {
			_ = ch.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		c, creqs, err := ch.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer c.Close()
			for req := range creqs {
				switch req.Type {
				case "subsystem":
					var payload struct{ Name string }
					_ = ssh.Unmarshal(req.Payload, &payload)
					if payload.Name != "sftp" {
						_ = req.Reply(false, nil)
						return
					}
					_ = req.Reply(true, nil)
					srv, err := sftp.NewServer(c, sftp.WithServerWorkingDirectory(root))
					if err != nil {
						return
					}
					_ = srv.Serve()
					_ = srv.Close()
					return
				case "exec":
					var payload struct{ Command string }
					_ = ssh.Unmarshal(req.Payload, &payload)
					_ = req.Reply(true, nil)
					cmd := exec.Command("sh", "-c", payload.Command)
					cmd.Dir = root
					cmd.Stdout = c
					cmd.Stderr = c.Stderr()
					status := uint32(0)
					if err := cmd.Run(); err != nil {
						if ee, ok := err.(*exec.ExitError); ok {
							status = uint32(ee.ExitCode())
						} else {
							status = 1
						}
					}
					_, _ = c.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
					return
				default:
					_ = req.Reply(false, nil)
				}
			}
		}()
	}
}

func dialTest(t *testing.T) (*ssh.Client, string) {
	t.Helper()
	host, port, auth, root := startTestSSHServer(t)
	client, err := Dial(host, port, auth)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, root
}

func TestWriteFileBytesAtomicModeAndBackup(t *testing.T) {
	client, root := dialTest(t)

	// First write with mode 0640 (e.g. .env).
	if err := WriteFileBytes(client, "app.env", []byte("TOKEN=abc\n"), WriteOptions{Mode: 0640}); err != nil {
		t.Fatalf("first write: %v", err)
	}
	fi, err := os.Stat(filepath.Join(root, "app.env"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if got := fi.Mode().Perm(); got != 0640 {
			t.Fatalf("mode = %04o, want 0640", got)
		}
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.Contains(e.Name(), "lmt-tmp") {
			t.Fatalf("staging file left behind: %s", e.Name())
		}
	}

	// Second write with backup: old file preserved, new content atomic.
	payload := []byte("TOKEN=xyz\n")
	if err := WriteFileBytes(client, "app.env", payload, WriteOptions{Mode: 0600, Backup: true}); err != nil {
		t.Fatalf("backup write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "app.env"))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("content = %q, err=%v", got, err)
	}
	old, err := os.ReadFile(filepath.Join(root, "app.env.bak"))
	if err != nil || string(old) != "TOKEN=abc\n" {
		t.Fatalf("backup = %q, err=%v", old, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(root, "app.env")); err != nil || fi.Mode().Perm() != 0600 {
			t.Fatalf("replaced mode = %v, err=%v", fi, err)
		}
	}
}

func TestUploadLocalFileBinary14MB(t *testing.T) {
	client, root := dialTest(t)

	// 14 MiB pseudo-binary payload with NUL bytes and invalid UTF-8.
	data := make([]byte, 14<<20)
	_, _ = rand.Read(data)
	local := filepath.Join(t.TempDir(), "am-api-linux")
	if err := os.WriteFile(local, data, 0644); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)

	n, err := UploadLocalFile(client, local, "am-api-linux", WriteOptions{Mode: 0755})
	if err != nil {
		t.Fatalf("UploadLocalFile: %v", err)
	}
	if n != int64(len(data)) {
		t.Fatalf("uploaded %d bytes, want %d", n, len(data))
	}
	got, err := os.ReadFile(filepath.Join(root, "am-api-linux"))
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(got); sum != want {
		t.Fatalf("SHA-256 mismatch after upload: %x vs %x", sum, want)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(root, "am-api-linux")); err != nil || fi.Mode().Perm() != 0755 {
			t.Fatalf("executable mode = %v, err=%v", fi, err)
		}
	}
}

func TestReadFileRange(t *testing.T) {
	client, _ := dialTest(t)
	if err := WriteFileBytes(client, "chunk.bin", []byte("0123456789"), WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFileRange(client, "chunk.bin", 3, 4)
	if err != nil || string(got) != "3456" {
		t.Fatalf("ReadFileRange = %q, err=%v", got, err)
	}
	got, err = ReadFileRange(client, "chunk.bin", 8, 100)
	if err != nil || string(got) != "89" {
		t.Fatalf("ReadFileRange tail = %q, err=%v", got, err)
	}
}

func TestRunWithWritersStreamsOutput(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	client, _ := dialTest(t)
	var out, errOut buf
	res, err := RunWithWriters(context.Background(), client, "echo hello; echo oops >&2; exit 7", &out, &errOut)
	if err != nil {
		t.Fatalf("RunWithWriters: %v", err)
	}
	if res.ExitCode != 7 || strings.TrimSpace(out.String()) != "hello" || strings.TrimSpace(errOut.String()) != "oops" {
		t.Fatalf("res=%+v stdout=%q stderr=%q", res, out.String(), errOut.String())
	}
}

func TestUploadLocalFileRejectsDirectory(t *testing.T) {
	client, _ := dialTest(t)
	dir := t.TempDir()
	if _, err := UploadLocalFile(client, dir, "target", WriteOptions{}); err == nil {
		t.Fatal("expected error for directory source")
	}
	if _, err := UploadLocalFile(client, filepath.Join(dir, "missing"), "target", WriteOptions{}); err == nil {
		t.Fatal("expected error for missing source")
	}
}

var _ io.Writer = (*buf)(nil)
