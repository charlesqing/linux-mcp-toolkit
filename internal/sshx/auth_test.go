package sshx

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// ed25519GenerateKey generates a fresh Ed25519 keypair.
func ed25519GenerateKey() (ed25519.PublicKey, ed25519.PrivateKey, error) {
	return ed25519.GenerateKey(rand.Reader)
}

// makeTestKey returns a PEM-encoded Ed25519 key, optionally encrypted.
func makeTestKey(t *testing.T, passphrase string) []byte {
	t.Helper()
	_, priv, err := ed25519GenerateKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	var block *pem.Block
	if passphrase == "" {
		block, err = ssh.MarshalPrivateKey(priv, "")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return pem.EncodeToMemory(block)
}

func TestParseKeyPlain(t *testing.T) {
	signer, err := parseKey(makeTestKey(t, ""), "")
	if err != nil {
		t.Fatalf("parse plain key: %v", err)
	}
	if signer.PublicKey().Type() != "ssh-ed25519" {
		t.Fatalf("unexpected key type %s", signer.PublicKey().Type())
	}
}

func TestParseKeyEncrypted(t *testing.T) {
	pem := makeTestKey(t, "secret")

	if _, err := parseKey(pem, ""); err == nil || !strings.Contains(err.Error(), "passphrase-protected") {
		t.Fatalf("want passphrase-protected error, got %v", err)
	}
	signer, err := parseKey(pem, "secret")
	if err != nil {
		t.Fatalf("parse encrypted key with passphrase: %v", err)
	}
	if signer.PublicKey().Type() != "ssh-ed25519" {
		t.Fatalf("unexpected key type %s", signer.PublicKey().Type())
	}
}

func TestParseKeyGarbage(t *testing.T) {
	if _, err := parseKey([]byte("not a key"), ""); err == nil {
		t.Fatal("want error for garbage PEM")
	}
}

func TestAuthMethods(t *testing.T) {
	// Password only.
	a := Auth{Username: "u", Password: "p"}
	ms, err := a.methods()
	if err != nil || len(ms) != 1 {
		t.Fatalf("password-only: methods=%d err=%v", len(ms), err)
	}

	// Password + inline key.
	a.PrivateKey = string(makeTestKey(t, ""))
	ms, err = a.methods()
	if err != nil || len(ms) != 2 {
		t.Fatalf("password+key: methods=%d err=%v", len(ms), err)
	}

	// Key path that does not exist.
	a2 := Auth{Username: "u", KeyPath: t.TempDir() + "/missing.pem"}
	if _, err := a2.methods(); err == nil || !strings.Contains(err.Error(), "read private key") {
		t.Fatalf("want read error, got %v", err)
	}

	// Nothing supplied.
	if !(Auth{Username: "u"}).Empty() {
		t.Fatal("Empty() should be true without credentials")
	}
}
