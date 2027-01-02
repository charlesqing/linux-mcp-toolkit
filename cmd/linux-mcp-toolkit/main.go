// linux-mcp-toolkit is the Go implementation of the linux-mcp-toolkit MCP
// server (port of the Python package v1.0.16, FastMCP + paramiko).
//
// Usage:
//
//	linux-mcp-toolkit                 stdio transport (default; for MCP clients)
//	linux-mcp-toolkit http [...]      Streamable HTTP transport (shared daemon)
//	linux-mcp-toolkit --version       print version and exit
//
// Environment: HOST, PORT, USERNAME, PASSWORD provide the default SSH target
// (injected by the MCP host via the `env` block in mcp.json). HTTP mode adds
// LMT_HTTP_HOST / LMT_HTTP_PORT / LMT_HTTP_PATH / LMT_HTTP_TOKEN.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/server"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
	"github.com/charlesqing/linux-mcp-toolkit/internal/tools"
	"github.com/charlesqing/linux-mcp-toolkit/internal/transport"
	"github.com/charlesqing/linux-mcp-toolkit/internal/version"
)

const httpUsage = `linux-mcp-toolkit — MCP server for Linux host management

Usage:
  linux-mcp-toolkit               stdio transport (default; for MCP clients)
  linux-mcp-toolkit http [...]    Streamable HTTP transport (shared daemon)
  linux-mcp-toolkit --version     print version and exit

HTTP flags (env fallbacks in parentheses):
  --host      bind host (LMT_HTTP_HOST, default 127.0.0.1)
  --port      bind port (LMT_HTTP_PORT, default 9210)
  --path      MCP endpoint path (LMT_HTTP_PATH, default /mcp)
  --token     Bearer token, required off-loopback (LMT_HTTP_TOKEN)
  --stateless serve stateless sessions (no Mcp-Session-Id)
`

func main() {
	args := os.Args[1:]
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("linux-mcp-toolkit", version.PackageVersion)
		return
	}
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Print(httpUsage)
		return
	}

	cfg := config.Load()
	sessions := sshx.NewManager()
	tasks := tools.NewTaskManager()
	pool := sshx.NewPool()
	defer pool.Close()

	s := server.NewMCPServer("linux-mcp-toolkit", version.PackageVersion,
		server.WithRecovery(),
		server.WithLogging(),
	)
	tools.RegisterAll(s, cfg, sessions, tasks, pool)

	if len(args) > 0 && args[0] == "http" {
		if err := runHTTP(s, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	fmt.Fprintf(os.Stderr, "[linux-mcp-toolkit] %s starting (stdio); default host %s (username %s)\n",
		version.PackageVersion, cfg.Host, cfg.Username)
	if err := server.ServeStdio(s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runHTTP parses http-subcommand flags and serves Streamable HTTP.
func runHTTP(s *server.MCPServer, args []string) error {
	opts, err := parseHTTPFlags(args)
	if err != nil {
		return err
	}
	return transport.RunHTTP(opts, s)
}

func parseHTTPFlags(args []string) (transport.HTTPOptions, error) {
	fs := flag.NewFlagSet("http", flag.ContinueOnError)
	host := fs.String("host", envOr("LMT_HTTP_HOST", "127.0.0.1"), "bind host")
	port := fs.Int("port", envIntOr("LMT_HTTP_PORT", 9210), "bind port")
	path := fs.String("path", envOr("LMT_HTTP_PATH", "/mcp"), "MCP endpoint path")
	token := fs.String("token", strings.TrimSpace(os.Getenv("LMT_HTTP_TOKEN")), "Bearer token (required off-loopback)")
	stateless := fs.Bool("stateless", false, "serve stateless sessions")
	if err := fs.Parse(args); err != nil {
		return transport.HTTPOptions{}, err
	}
	return transport.HTTPOptions{
		Host:      *host,
		Port:      *port,
		Path:      *path,
		Token:     *token,
		Stateless: *stateless,
	}, nil
}

func envOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

func envIntOr(name string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return fallback
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	return fallback
}
