package sshx

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	defaultPoolTTL     = 2 * time.Minute // idle connections are closed and evicted
	defaultPoolMaxSize = 64              // upper bound on cached SSH connections
)

// Pool caches SSH client connections for one-shot commands, SFTP operations
// and batch runs so repeated tool calls to the same host skip the TCP +
// authentication handshake. Interactive PTY sessions and detached background
// tasks keep their own dedicated connections.
type Pool struct {
	mu      sync.Mutex
	conns   map[string]*pooledConn
	ttl     time.Duration
	maxSize int
}

type pooledConn struct {
	client   *ssh.Client
	lastUsed time.Time
}

func NewPool() *Pool {
	return &Pool{
		conns:   make(map[string]*pooledConn),
		ttl:     defaultPoolTTL,
		maxSize: defaultPoolMaxSize,
	}
}

// PoolKey identifies a cached connection by target and credential fingerprint
// (never by storing raw secrets in the map key).
func PoolKey(host string, port int, auth Auth) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		auth.Password, auth.PrivateKey, auth.KeyPath, auth.KeyPassphrase,
	}, "\x00")))
	return fmt.Sprintf("%s|%s|%s", net.JoinHostPort(host, strconv.Itoa(port)), auth.Username,
		hex.EncodeToString(sum[:8]))
}

// Get returns a cached live connection (hit=true) or dials a new one.
// Connections are never shared concurrently with shell state: callers run
// independent channels over the SSH transport, which is multiplexed.
func (p *Pool) Get(host string, port int, auth Auth) (*ssh.Client, bool, error) {
	key := PoolKey(host, port, auth)
	now := time.Now()

	p.mu.Lock()
	p.evictLocked(now)
	if e, ok := p.conns[key]; ok {
		e.lastUsed = now
		p.mu.Unlock()
		return e.client, true, nil
	}
	p.mu.Unlock()

	// Dial outside the lock so parallel batch workers do not serialise on SSH
	// handshakes.
	c, err := Dial(host, port, auth)
	if err != nil {
		return nil, false, err
	}

	p.mu.Lock()
	p.evictLocked(now)
	// Another worker may have connected to the same target meanwhile.
	if e, ok := p.conns[key]; ok {
		p.mu.Unlock()
		_ = c.Close()
		return e.client, true, nil
	}
	for len(p.conns) >= p.maxSize {
		if !p.evictOldestLocked() {
			break
		}
	}
	p.conns[key] = &pooledConn{client: c, lastUsed: now}
	p.mu.Unlock()
	return c, false, nil
}

// Invalidate drops a cached connection if it still matches expected (pass nil
// to drop whatever is cached for the key). Safe to call on already-dead links.
func (p *Pool) Invalidate(host string, port int, auth Auth, expected *ssh.Client) {
	key := PoolKey(host, port, auth)
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.conns[key]
	if !ok {
		return
	}
	if expected != nil && e.client != expected {
		return
	}
	delete(p.conns, key)
	_ = e.client.Close()
}

// Size reports how many connections are currently cached.
func (p *Pool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.conns)
}

// Close closes and clears every cached connection.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, e := range p.conns {
		_ = e.client.Close()
		delete(p.conns, k)
	}
}

func (p *Pool) evictLocked(now time.Time) {
	for k, e := range p.conns {
		if now.Sub(e.lastUsed) > p.ttl {
			delete(p.conns, k)
			_ = e.client.Close()
		}
	}
}

func (p *Pool) evictOldestLocked() bool {
	var oldestKey string
	var oldest time.Time
	found := false
	for k, e := range p.conns {
		if !found || e.lastUsed.Before(oldest) {
			oldest, oldestKey, found = e.lastUsed, k, true
		}
	}
	if !found {
		return false
	}
	_ = p.conns[oldestKey].client.Close()
	delete(p.conns, oldestKey)
	return true
}

// IsRetryableConnError reports whether a failure is a transport-level problem
// worth retrying once on a fresh SSH connection. Command timeouts and ordinary
// non-zero exit codes are excluded so business failures are not run twice.
func IsRetryableConnError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "command timed out") || strings.Contains(msg, "context deadline exceeded") {
		return false
	}
	for _, pat := range []string{
		"eof", "connection reset", "forcibly closed", "wsarecv", "wsasend",
		"broken pipe", "closed network connection",
		"use of closed network connection", "client transport was closed",
		"transport closed", "connection refused", "handshake failed",
		"failed to open channel", "unexpected packet",
	} {
		if strings.Contains(msg, pat) {
			return true
		}
	}
	return false
}
