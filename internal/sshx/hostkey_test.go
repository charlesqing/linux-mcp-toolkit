package sshx

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func knownhostsLine(addr string, key ssh.PublicKey) string {
	return knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)
}

func testRemote(addr string) net.Addr {
	host, port, _ := net.SplitHostPort(addr)
	p, _ := strconv.Atoi(port)
	return &net.TCPAddr{IP: net.ParseIP(host), Port: p}
}

func hostSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestHostKeyTOFUAndMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	t.Setenv("LMT_KNOWN_HOSTS", path)
	t.Setenv("LMT_STRICT_HOST_KEY", "")

	v := verifierFor(path, false)
	cb := v.callback()
	addr := "192.168.0.123:22"
	k1 := hostSigner(t).PublicKey()
	k2 := hostSigner(t).PublicKey()

	remote := testRemote(addr)
	// First connection: key is learned and persisted.
	if err := cb(addr, remote, k1); err != nil {
		t.Fatalf("first connect (TOFU): %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "192.168.0.123") {
		t.Fatalf("known_hosts not written: %q, err=%v", data, err)
	}
	// Same key on a fresh verifier: accepted without writing again.
	if err := verifierFor(path, false).callback()(addr, remote, k1); err != nil {
		t.Fatalf("second connect: %v", err)
	}
	// Changed key: must always be rejected (MITM protection).
	if err := verifierFor(path, false).callback()(addr, remote, k2); err == nil ||
		!strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("changed key should be rejected, got %v", err)
	}
}

func TestHostKeyStrictMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	v := verifierFor(path, true)
	key := hostSigner(t).PublicKey()
	remote := testRemote("10.0.0.5:22")
	if err := v.callback()("10.0.0.5:22", remote, key); err == nil ||
		!strings.Contains(err.Error(), "LMT_STRICT_HOST_KEY") {
		t.Fatalf("strict mode must reject unknown host, got %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("strict mode must not create known_hosts")
	}
	// Pre-register the key, then strict mode accepts it.
	if err := appendKnownHost(path, knownhostsLine("10.0.0.5:22", key)); err != nil {
		t.Fatal(err)
	}
	if err := verifierFor(path, true).callback()("10.0.0.5:22", remote, key); err != nil {
		t.Fatalf("strict mode should accept known key: %v", err)
	}
}

func TestHostKeyUnwritablePinsInMemory(t *testing.T) {
	// path points inside a regular file, so MkdirAll/OpenFile cannot create it.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "known_hosts")
	v := verifierFor(path, false)
	cb := v.callback()
	k1 := hostSigner(t).PublicKey()
	k2 := hostSigner(t).PublicKey()
	remote := testRemote("[::1]:2222")
	if err := cb("[::1]:2222", remote, k1); err != nil {
		t.Fatalf("TOFU with unwritable known_hosts should pin in memory: %v", err)
	}
	if err := cb("[::1]:2222", remote, k1); err != nil {
		t.Fatalf("pinned key should be accepted: %v", err)
	}
	if err := cb("[::1]:2222", remote, k2); err == nil ||
		!strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("changed key must be rejected even with memory pin, got %v", err)
	}
}

func TestHostKeyAdditionalAlgorithmTOFU(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known_hosts")
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecSigner, err := ssh.NewSignerFromKey(ecPriv)
	if err != nil {
		t.Fatal(err)
	}
	addr := "10.0.0.7:22"
	remote := testRemote(addr)
	if err := appendKnownHost(path, knownhostsLine(addr, ecSigner.PublicKey())); err != nil {
		t.Fatal(err)
	}
	ed1 := hostSigner(t).PublicKey()
	ed2 := hostSigner(t).PublicKey()
	// An additional key algorithm on a known host is learned via TOFU.
	if err := verifierFor(path, false).callback()(addr, remote, ed1); err != nil {
		t.Fatalf("additional algorithm TOFU: %v", err)
	}
	// Changing that algorithm's key afterwards is still rejected.
	if err := verifierFor(path, false).callback()(addr, remote, ed2); err == nil ||
		!strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("changed same-algorithm key should be rejected, got %v", err)
	}
	// Strict mode must reject an unlisted algorithm.
	strictPath := filepath.Join(t.TempDir(), "known_hosts")
	if err := appendKnownHost(strictPath, knownhostsLine(addr, ecSigner.PublicKey())); err != nil {
		t.Fatal(err)
	}
	if err := verifierFor(strictPath, true).callback()(addr, remote, ed1); err == nil {
		t.Fatal("strict mode should reject an unlisted key algorithm")
	}
}

func TestHostKeySettings(t *testing.T) {
	t.Setenv("LMT_KNOWN_HOSTS", "/tmp/custom_known_hosts")
	t.Setenv("LMT_STRICT_HOST_KEY", "true")
	path, strict := hostKeySettings()
	if path != "/tmp/custom_known_hosts" || !strict {
		t.Fatalf("hostKeySettings = %q, %v", path, strict)
	}
}
