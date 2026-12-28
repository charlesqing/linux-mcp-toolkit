package transport

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTokenEqual(t *testing.T) {
	if !tokenEqual("secret", "secret") {
		t.Error("tokenEqual same token should pass")
	}
	if tokenEqual("wrong", "secret") {
		t.Error("tokenEqual wrong token should fail")
	}
	if tokenEqual("", "secret") {
		t.Error("tokenEqual empty should fail")
	}
}

func TestBearerGuard(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := bearerGuard("tok", next)

	// Missing / wrong token → 401.
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("no auth header = %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer wrong")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong token = %d", w.Code)
	}

	// Correct token → passes through.
	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("Authorization", "Bearer tok")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("good token = %d", w.Code)
	}
}

func TestBearerGuardNoTokenRejectsForwarded(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := bearerGuard("", next)

	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Errorf("plain loopback request = %d", w.Code)
	}

	r = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Header.Set("X-Forwarded-For", "10.1.2.3")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("forwarded without token = %d", w.Code)
	}
}

func TestOriginAllowed(t *testing.T) {
	good := []struct{ origin, host string }{
		{"", "192.168.0.123:9210"}, // non-browser MCP clients omit Origin
		{"http://192.168.0.123:9210", "192.168.0.123:9210"},
		{"https://mcp.example.com", "mcp.example.com"},
	}
	for _, c := range good {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Origin", c.origin)
		r.Host = c.host
		if !originAllowed(r) {
			t.Errorf("originAllowed(%q, host=%q) should be true", c.origin, c.host)
		}
	}
	bad := []struct{ origin, host string }{
		{"http://evil.example.com", "192.168.0.123:9210"},
		{"null", "192.168.0.123:9210"},
		{"http://192.168.0.123:9210/evil", "192.168.0.123:9210"},
		{"ftp://192.168.0.123:9210", "192.168.0.123:9210"},
	}
	for _, c := range bad {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Origin", c.origin)
		r.Host = c.host
		if originAllowed(r) {
			t.Errorf("originAllowed(%q, host=%q) should be false", c.origin, c.host)
		}
	}
}

func TestBearerGuardRejectsCrossOrigin(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := bearerGuard("tok", next)
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Host = "192.168.0.123:9210"
	r.Header.Set("Authorization", "Bearer tok")
	r.Header.Set("Origin", "http://evil.example.com")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("cross-origin with valid token = %d, want 403", w.Code)
	}
}

func TestIsLoopbackHost(t *testing.T) {
	for _, c := range []string{"127.0.0.1", "localhost", "::1", ""} {
		if !isLoopbackHost(c) {
			t.Errorf("isLoopbackHost(%q) should be true", c)
		}
	}
	for _, c := range []string{"0.0.0.0", "192.168.0.123", "example.com"} {
		if isLoopbackHost(c) {
			t.Errorf("isLoopbackHost(%q) should be false", c)
		}
	}
}
