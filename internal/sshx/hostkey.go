package sshx

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Host key verification policy:
//
//   - Keys already present in the known_hosts file (LMT_KNOWN_HOSTS, default
//     ~/.ssh/known_hosts) are checked on every connection. A changed key is
//     always rejected — never silently re-trusted.
//   - Unknown hosts follow trust-on-first-use (TOFU): the key is appended to
//     known_hosts when writable, otherwise pinned in memory for the lifetime
//     of the process. Set LMT_STRICT_HOST_KEY=1 to disable TOFU entirely and
//     require every host to be pre-registered.
//
// This replaces ssh.InsecureIgnoreHostKey(), which accepted any key on every
// connection and offered no protection against man-in-the-middle attacks.
var (
	verifiersMu sync.Mutex
	verifiers   = make(map[string]*hostKeyVerifier)
)

type hostKeyVerifier struct {
	mu      sync.Mutex
	path    string
	strict  bool
	state   string              // known_hosts size+mtime, to pick up external updates
	checked ssh.HostKeyCallback // nil until first use
	pinned  map[string]string   // addr -> authorized key line, for read-only known_hosts
}

func hostKeySettings() (path string, strict bool) {
	path = strings.TrimSpace(os.Getenv("LMT_KNOWN_HOSTS"))
	if path == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, ".ssh", "known_hosts")
		} else {
			path = filepath.Join(os.TempDir(), "linux-mcp-toolkit", "known_hosts")
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LMT_STRICT_HOST_KEY"))) {
	case "1", "true", "yes", "strict":
		strict = true
	}
	return path, strict
}

func verifierFor(path string, strict bool) *hostKeyVerifier {
	key := path + "\x00" + fmt.Sprint(strict)
	verifiersMu.Lock()
	defer verifiersMu.Unlock()
	v := verifiers[key]
	if v == nil {
		v = &hostKeyVerifier{path: path, strict: strict, pinned: make(map[string]string)}
		verifiers[key] = v
	}
	return v
}

func (v *hostKeyVerifier) callback() ssh.HostKeyCallback {
	return func(addr string, remote net.Addr, key ssh.PublicKey) error {
		v.mu.Lock()
		defer v.mu.Unlock()

		state := knownHostsState(v.path)
		if v.checked == nil || v.state != state {
			cb, err := loadKnownHosts(v.path)
			if err != nil {
				return err
			}
			v.checked = cb
			v.state = state
		}
		err := v.checked(addr, remote, key)
		if err == nil {
			return nil
		}
		var ke *knownhosts.KeyError
		if !errors.As(err, &ke) {
			return err
		}
		if len(ke.Want) > 0 {
			sameAlgo := false
			for _, want := range ke.Want {
				if want.Key.Type() == key.Type() {
					sameAlgo = true
					break
				}
			}
			// A different key for an algorithm already recorded is a real
			// change (MITM) and always refused. A host presenting an additional
			// algorithm (e.g. ed25519 alongside an older RSA entry) is handled
			// below as TOFU unless strict mode is enabled.
			if sameAlgo || v.strict {
				return fmt.Errorf("host key mismatch for %s: remote key changed; refusing to connect (check %s)", addr, v.path)
			}
		}

		// Host (or this key algorithm) is not yet known. Never bypass strict.
		line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key)
		if pin, ok := v.pinned[addr+"|"+key.Type()]; ok && pin != line {
			return fmt.Errorf("host key mismatch for %s: remote key changed since the first connection", addr)
		}
		if v.strict {
			return fmt.Errorf("host key for %s is not in %s (LMT_STRICT_HOST_KEY is enabled)", addr, v.path)
		}
		if err := appendKnownHost(v.path, line); err != nil {
			// Cannot persist (e.g. ProtectHome/read-only filesystem): pin in
			// memory so a changed key is still detected during this process.
			v.pinned[addr+"|"+key.Type()] = line
			return nil
		}
		v.pinned[addr+"|"+key.Type()] = line
		cb, err := loadKnownHosts(v.path)
		if err != nil {
			return err
		}
		v.checked = cb
		v.state = knownHostsState(v.path)
		return nil
	}
}

func knownHostsState(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return "missing"
	}
	return fmt.Sprintf("%d:%d", fi.Size(), fi.ModTime().UnixNano())
}

func loadKnownHosts(path string) (ssh.HostKeyCallback, error) {
	// Treat any stat failure (missing file, parent path not a directory, ...)
	// as "no known hosts yet". appendKnownHost will then either create the
	// file or fall back to the in-memory pin; strict mode still rejects the
	// unknown key. A file that exists but is malformed still fails closed in
	// knownhosts.New.
	if _, err := os.Stat(path); err != nil {
		return func(string, net.Addr, ssh.PublicKey) error {
			return &knownhosts.KeyError{}
		}, nil
	}
	return knownhosts.New(path)
}

func appendKnownHost(path, line string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(strings.TrimRight(line, "\r\n") + "\n")
	return err
}
