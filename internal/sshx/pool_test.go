package sshx

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
)

func TestPoolKeySeparatesTargetsAndCredentials(t *testing.T) {
	a1 := Auth{Username: "root", Password: "secret-one"}
	a2 := Auth{Username: "root", Password: "secret-two"}
	a3 := Auth{Username: "root", Password: "secret-one", PrivateKey: "KEY"}
	if PoolKey("10.0.0.1", 22, a1) == PoolKey("10.0.0.1", 22, a2) {
		t.Error("different passwords must map to different keys")
	}
	if PoolKey("10.0.0.1", 22, a1) == PoolKey("10.0.0.1", 22, a3) {
		t.Error("added key must change the pool key")
	}
	if PoolKey("10.0.0.1", 22, a1) == PoolKey("10.0.0.1", 2222, a1) {
		t.Error("different ports must map to different keys")
	}
	if strings.Contains(PoolKey("10.0.0.1", 22, a1), "secret-one") {
		t.Error("pool key must not leak plaintext password")
	}
}

func TestIsRetryableConnError(t *testing.T) {
	retryable := []string{
		"EOF", "read tcp: read: connection reset by peer", "write: broken pipe",
		"ssh: client transport was closed", "use of closed network connection",
		"ssh: failed to open channel", "dial tcp: connect: connection refused",
		// Windows Winsock wording observed when a remote host drops the link.
		"read tcp 192.168.0.128:12992->192.168.0.123:22: wsarecv: An existing connection was forcibly closed by the remote host.",
		"write tcp 192.168.0.128:12992->192.168.0.123:22: wsasend: An existing connection was forcibly closed by the remote host.",
	}
	for _, msg := range retryable {
		if !IsRetryableConnError(errors.New(msg)) {
			t.Errorf("expected retryable: %q", msg)
		}
	}
	notRetry := []string{
		"command timed out: context deadline exceeded", "exit status 2",
		"file does not exist", "permission denied", "no such file",
	}
	for _, msg := range notRetry {
		if IsRetryableConnError(errors.New(msg)) {
			t.Errorf("must not retry: %q", msg)
		}
	}
	if IsRetryableConnError(nil) {
		t.Error("nil must not be retryable")
	}
}

func TestPoolCachesAndReconnectsAfterFailure(t *testing.T) {
	host, port, auth, _ := startTestSSHServer(t)
	p := NewPool()
	defer p.Close()

	c1, hit, err := p.Get(host, port, auth)
	if err != nil || hit {
		t.Fatalf("first Get: hit=%v err=%v", hit, err)
	}
	c2, hit, err := p.Get(host, port, auth)
	if err != nil || !hit || c2 != c1 {
		t.Fatalf("second Get should hit cache: hit=%v same=%v err=%v", hit, c2 == c1, err)
	}
	if p.Size() != 1 {
		t.Fatalf("pool size = %d, want 1", p.Size())
	}
	res, err := Run(context.Background(), c2, "echo reused")
	if err != nil || strings.TrimSpace(res.Stdout) != "reused" {
		t.Fatalf("pooled exec = %q err=%v", res.Stdout, err)
	}

	// Simulate a dead cached link, then follow the exact recovery path tools use.
	_ = c1.Close()
	_, runErr := Run(context.Background(), c1, "echo on-dead-link")
	if runErr == nil {
		t.Fatal("expected error on closed client")
	}
	t.Logf("dead-link error: %v (retryable=%v)", runErr, IsRetryableConnError(runErr))
	if !IsRetryableConnError(runErr) {
		t.Fatalf("dead-link error %v is not classified as retryable", runErr)
	}
	p.Invalidate(host, port, auth, c1)
	c3, hit, err := p.Get(host, port, auth)
	if err != nil || hit || c3 == c1 {
		t.Fatalf("Get after Invalidate should dial fresh: hit=%v same=%v err=%v", hit, c3 == c1, err)
	}
	res, err = Run(context.Background(), c3, "echo fresh")
	if err != nil || strings.TrimSpace(res.Stdout) != "fresh" {
		t.Fatalf("fresh exec = %q err=%v", res.Stdout, err)
	}
}

func TestPoolConcurrentGetSameHost(t *testing.T) {
	host, port, auth, _ := startTestSSHServer(t)
	p := NewPool()
	defer p.Close()

	const n = 16
	clients := make([]any, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, _, err := p.Get(host, port, auth)
			if err == nil {
				clients[i] = c
			}
		}(i)
	}
	wg.Wait()
	if p.Size() != 1 {
		t.Fatalf("concurrent Get cached %d connections, want 1", p.Size())
	}
	for i := 1; i < n; i++ {
		if clients[i] != clients[0] {
			t.Fatal("all concurrent callers should share one cached client")
		}
	}
}
