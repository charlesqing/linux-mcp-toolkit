package sshx

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/crypto/ssh"
)

// Auth holds credentials for one SSH connection: password, private key or
// both (they are tried together when the server supports the methods).
// The private key may be passed inline (PEM content) or as a file path on
// the machine running this MCP server.
type Auth struct {
	Username      string
	Password      string
	PrivateKey    string // PEM content
	KeyPath       string // PEM file path
	KeyPassphrase string // for encrypted keys
}

// Empty reports whether no credential at all was supplied.
func (a Auth) Empty() bool {
	return a.Password == "" && a.PrivateKey == "" && a.KeyPath == ""
}

// methods builds the ssh.AuthMethod list. Returns an error when a key was
// supplied but cannot be parsed (bad PEM, missing passphrase, ...).
func (a Auth) methods() ([]ssh.AuthMethod, error) {
	var ms []ssh.AuthMethod
	if a.Password != "" {
		ms = append(ms, ssh.Password(a.Password))
	}

	var pemData []byte
	switch {
	case a.PrivateKey != "":
		pemData = []byte(a.PrivateKey)
	case a.KeyPath != "":
		data, err := os.ReadFile(a.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("read private key %s: %w", a.KeyPath, err)
		}
		pemData = data
	}

	if len(pemData) > 0 {
		signer, err := parseKey(pemData, a.KeyPassphrase)
		if err != nil {
			return nil, err
		}
		ms = append(ms, ssh.PublicKeys(signer))
	}
	return ms, nil
}

// parseKey parses a PEM private key, optionally decrypting it.
func parseKey(data []byte, passphrase string) (ssh.Signer, error) {
	if passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
	}
	signer, err := ssh.ParsePrivateKey(data)
	if err != nil {
		var pme *ssh.PassphraseMissingError
		if errors.As(err, &pme) {
			return nil, fmt.Errorf("private key is passphrase-protected; pass key_passphrase")
		}
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	return signer, nil
}
