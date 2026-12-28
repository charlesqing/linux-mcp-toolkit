// Package transport serves the MCP server over stdio (default) or Streamable
// HTTP (for a shared daemon managing many hosts).
package transport

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/mark3labs/mcp-go/server"
)

// HTTPOptions configures the Streamable HTTP listener.
type HTTPOptions struct {
	Host      string // bind address; loopback-only when Token is empty
	Port      int
	Path      string // MCP endpoint path, default /mcp
	Token     string // required for non-loopback binds (fail closed)
	Stateless bool   // stateless mode: no Mcp-Session-Id tracking
}

var bearerRe = regexp.MustCompile(`(?i)^Bearer\s+(\S+)$`)

// RunHTTP serves MCP over Streamable HTTP with Bearer auth and a healthz
// probe. Mirrors docmost-mcp-server: fail closed on non-loopback binds
// without a token, constant-time token comparison, graceful shutdown.
func RunHTTP(opts HTTPOptions, s *server.MCPServer) error {
	if !strings.HasPrefix(opts.Path, "/") {
		opts.Path = "/" + opts.Path
	}
	if opts.Token == "" && !isLoopbackHost(opts.Host) {
		return fmt.Errorf("refusing to bind non-loopback %q without a token: set --token or LMT_HTTP_TOKEN (or bind 127.0.0.1)", opts.Host)
	}

	srvOpts := []server.StreamableHTTPOption{server.WithEndpointPath(opts.Path)}
	// mark3labs v1.10: the default manager generates session IDs but still
	// requires clients to echo them back. Use the real stateless manager for
	// --stateless, and the explicit stateful manager otherwise.
	if opts.Stateless {
		srvOpts = append(srvOpts, server.WithStateLess(true))
	} else {
		srvOpts = append(srvOpts, server.WithStateful(true))
	}
	mcpHandler := server.NewStreamableHTTPServer(s, srvOpts...)

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.Handle(opts.Path, bearerGuard(opts.Token, mcpHandler))

	addr := net.JoinHostPort(opts.Host, fmt.Sprintf("%d", opts.Port))
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      5 * time.Minute, // SSE streams need a generous write window
		IdleTimeout:       120 * time.Second,
	}

	fmt.Fprintf(os.Stderr, "[linux-mcp-toolkit] Streamable HTTP listening on http://%s%s (stateless=%v, token=%v)\n",
		addr, opts.Path, opts.Stateless, opts.Token != "")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()

	select {
	case err := <-serveErr:
		if err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return srv.Close()
		}
		return nil
	}
}

// bearerGuard enforces same-origin checks and Bearer auth when a token is
// configured. Without a token (loopback-only binds) requests are passed
// through, but proxy-forwarded requests are rejected so a reverse proxy cannot
// silently become a trust boundary.
func bearerGuard(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !originAllowed(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"forbidden: cross-origin request"}`)
			return
		}
		if token != "" {
			m := bearerRe.FindStringSubmatch(r.Header.Get("Authorization"))
			if m == nil || !tokenEqual(m[1], token) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":"unauthorized"}`)
				return
			}
		} else if hasForwardedHeaders(r.Header) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":"forbidden: forwarded requests require a configured token"}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// tokenEqual compares tokens in constant time via SHA-256 digests so the
// comparison cost never leaks the configured token's length.
func tokenEqual(supplied, configured string) bool {
	sup := sha256.Sum256([]byte(strings.TrimSpace(supplied)))
	cfg := sha256.Sum256([]byte(configured))
	return subtle.ConstantTimeCompare(sup[:], cfg[:]) == 1
}

// originAllowed blocks browser cross-origin (and DNS-rebinding style) requests
// while leaving non-browser MCP clients, which normally omit Origin, alone.
func originAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func hasForwardedHeaders(h http.Header) bool {
	return strings.TrimSpace(h.Get("X-Forwarded-For")) != "" ||
		strings.TrimSpace(h.Get("X-Real-IP")) != "" ||
		strings.TrimSpace(h.Get("Forwarded")) != ""
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" || strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
