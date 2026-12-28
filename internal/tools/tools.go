// Package tools registers the MCP tools: the Go port of the Python
// linux-mcp-toolkit v1.0.16 (main.py) plus the tools its README advertised
// but never shipped (quick_system_info, network_info, monitor_process) and
// execute_batch. Tool names, arguments and output wording follow the original
// so existing workflows keep working; file writes moved from `echo > path` to
// SFTP and session output detection was tightened.
package tools

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
)

const (
	maxReadBytes   = 64 << 10 // SFTP read cap; tool output is trimmed further
	maxBatchHosts  = 256      // upper bound for one execute_batch call
	maxCommandSecs = 300      // upper bound for explicit timeout arguments
	maxPingCount   = 20
)

var (
	pingHostRe    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
	serviceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.@-]{0,255}$`)
)

// authOf converts a resolved config into SSH credentials. Password and key
// auth are both offered when present — the server picks what it supports.
func authOf(c config.Config) sshx.Auth {
	return sshx.Auth{
		Username:      c.Username,
		Password:      c.Password,
		PrivateKey:    c.PrivateKey,
		KeyPath:       c.KeyPath,
		KeyPassphrase: c.KeyPassphrase,
	}
}

// RegisterAll wires every tool onto the server.
func RegisterAll(s *server.MCPServer, cfg config.Config, sessions *sshx.Manager) {
	// --- connectivity -------------------------------------------------------

	s.AddTool(
		mcp.NewTool("connect_default_host",
			mcp.WithDescription("Test the default host from env (HOST/PORT/USERNAME/PASSWORD or PRIVATE_KEY/KEY_PATH): runs whoami, hostname, uptime."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := cfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			client, err := sshx.Dial(cfg.Host, cfg.Port, authOf(cfg))
			if err != nil {
				return text(fmt.Sprintf("❌ 连接到 %s 失败: %v", cfg.Host, err)), nil
			}
			defer client.Close()
			res, err := sshx.Run(ctx, client, "whoami && hostname && uptime")
			if err != nil {
				return text(fmt.Sprintf("❌ 连接到 %s 失败: %v", cfg.Host, err)), nil
			}
			return text(fmt.Sprintf("✅ 成功连接到 %s\n系统信息:\n%s%s",
				cfg.Host, res.Stdout, errNote(res.Stderr))), nil
		})

	s.AddTool(
		mcp.NewTool("ping_host",
			mcp.WithDescription("Ping a host to check connectivity (cross-platform). Defaults to the HOST env value when host is omitted."),
			mcp.WithString("host", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("count", mcp.Description("Echo count (default 4)"), mcp.DefaultNumber(4)),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			host := argStr(a, "host")
			if host == "" {
				host = cfg.Host
			}
			if host == "" {
				return text("❌ 未提供host参数且未在环境变量或MCP配置中设置HOST"), nil
			}
			if err := validatePingHost(host); err != nil {
				return text(fmt.Sprintf("Ping %s: ❌ %v", host, err)), nil
			}
			count := argInt(a, "count", 4)
			if count < 1 {
				count = 4
			}
			if count > maxPingCount {
				count = maxPingCount
			}

			var cmd *exec.Cmd
			var label string
			if runtime.GOOS == "windows" {
				cmd = exec.Command("ping", "-n", strconv.Itoa(count), "-w", "1000", host)
				label = "windows"
			} else {
				cmd = exec.Command("ping", "-c", strconv.Itoa(count), "-W", "1", host)
				label = runtime.GOOS
			}
			cmd.SysProcAttr = sysProcAttr()

			var out byteBuf
			cmd.Stdout = &out
			cmd.Stderr = &out
			if err := cmd.Start(); err != nil {
				return text(fmt.Sprintf("Ping %s: ❌ Error: %v", host, err)), nil
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()

			var err error
			select {
			case err = <-done:
			case <-time.After(30 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				return text(fmt.Sprintf("Ping %s: ⏱️ Timeout after 30 seconds", host)), nil
			}

			var b strings.Builder
			fmt.Fprintf(&b, "Ping %s (%s):\n", host, label)
			fmt.Fprintf(&b, "Command: %s\n", strings.Join(cmd.Args, " "))
			if err == nil {
				fmt.Fprintf(&b, "Return code: 0\nOutput:\n%s\n✅ Host is reachable", decodeLocal(out.String()))
			} else {
				code := -1
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
				fmt.Fprintf(&b, "Return code: %d\nOutput:\n%s\n❌ Host is unreachable", code, decodeLocal(out.String()))
			}
			return text(b.String()), nil
		})

	// --- one-shot execution -------------------------------------------------

	s.AddTool(
		mcp.NewTool("execute_command",
			mcp.WithDescription("Execute a single Linux command over a fresh SSH connection (non-interactive). Returns exit code, stdout and stderr."),
			mcp.WithString("command", mcp.Required(), mcp.Description("Command line to execute")),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 30)"), mcp.DefaultNumber(30)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file on the machine running this server; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
			mcp.WithNumber("port", mcp.Description("SSH port; defaults to PORT env (22)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			rcfg := resolve(cfg, argsOf(req))
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			command := argStr(argsOf(req), "command")
			if command == "" {
				return text("❌ command is required"), nil
			}
			a := argsOf(req)
			timeout := timeoutOf(a, "timeout", 30)
			cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
			defer cancel()

			client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
			if err != nil {
				return text(fmt.Sprintf("Command execution failed: %v", err)), nil
			}
			defer client.Close()
			res, err := sshx.Run(cctx, client, command)
			if err != nil {
				return text(fmt.Sprintf("Command execution failed: %v\n%s%s", err, res.Stdout, res.Stderr)), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Exit code: %d\n", res.ExitCode)
			if res.Stdout != "" {
				fmt.Fprintf(&b, "Output:\n%s\n", res.Stdout)
			}
			if res.Stderr != "" {
				fmt.Fprintf(&b, "Error:\n%s\n", res.Stderr)
			}
			return text(b.String()), nil
		})

	s.AddTool(
		mcp.NewTool("service_control",
			mcp.WithDescription("Control a systemd service (systemctl start/stop/restart/status/enable/disable) and return its output."),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithString("service", mcp.Required(), mcp.Description("Service unit name, e.g. nginx")),
			mcp.WithString("action", mcp.Required(), mcp.Description("One of: start, stop, restart, status, enable, disable")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 30)"), mcp.DefaultNumber(30)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file on the machine running this server; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
			mcp.WithNumber("port", mcp.Description("SSH port; defaults to PORT env (22)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			action := argStr(a, "action")
			switch action {
			case "start", "stop", "restart", "status", "enable", "disable":
			default:
				return text(fmt.Sprintf("Invalid action. Supported: [start stop restart status enable disable]")), nil
			}
			service := argStr(a, "service")
			if service == "" {
				return text("❌ service is required"), nil
			}
			if !serviceNameRe.MatchString(service) {
				return text(fmt.Sprintf("❌ invalid systemd unit name: %q", service)), nil
			}
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			command := fmt.Sprintf("systemctl %s %s", action, shellQuote(service))
			cctx, cancel := context.WithTimeout(ctx, timeoutOf(a, "timeout", 30)+5*time.Second)
			defer cancel()
			client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
			if err != nil {
				return text(fmt.Sprintf("Command execution failed: %v", err)), nil
			}
			defer client.Close()
			res, err := sshx.Run(cctx, client, command)
			if err != nil {
				return text(fmt.Sprintf("Command execution failed: %v\n%s%s", err, res.Stdout, res.Stderr)), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Exit code: %d\n", res.ExitCode)
			if res.Stdout != "" {
				fmt.Fprintf(&b, "Output:\n%s\n", res.Stdout)
			}
			if res.Stderr != "" {
				fmt.Fprintf(&b, "Error:\n%s\n", res.Stderr)
			}
			return text(b.String()), nil
		})

	s.AddTool(
		mcp.NewTool("execute_batch",
			mcp.WithDescription("Execute one command on many hosts concurrently and aggregate results. Each host entry falls back to the env defaults for username/password/port. One-shot execution (no shell state)."),
			mcp.WithArray("hosts", mcp.Required(), mcp.Items(map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ip_address":     map[string]any{"type": "string"},
					"port":           map[string]any{"type": "number"},
					"username":       map[string]any{"type": "string"},
					"password":       map[string]any{"type": "string"},
					"private_key":    map[string]any{"type": "string", "description": "SSH private key PEM content"},
					"key_path":       map[string]any{"type": "string", "description": "Path to an SSH private key file on this machine"},
					"key_passphrase": map[string]any{"type": "string", "description": "Passphrase for the private key, if encrypted"},
				},
				"required": []string{"ip_address"},
			}), mcp.Description(`Host list, e.g. [{"ip_address":"192.168.0.123"},{"ip_address":"10.0.0.5","port":2222,"username":"ops","password":"..."}]`)),
			mcp.WithString("command", mcp.Required(), mcp.Description("Command line executed on every host")),
			mcp.WithNumber("timeout", mcp.Description("Per-host seconds before the command is killed (default 30)"), mcp.DefaultNumber(30)),
			mcp.WithNumber("max_parallel", mcp.Description("Concurrency cap (default 8)"), mcp.DefaultNumber(8)),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			command := argStr(a, "command")
			if command == "" {
				return text("❌ command is required"), nil
			}
			hosts, err := parseHosts(a["hosts"])
			if err != nil {
				return text("❌ hosts: " + err.Error()), nil
			}
			if len(hosts) == 0 {
				return text("❌ hosts is empty"), nil
			}
			if len(hosts) > maxBatchHosts {
				return text(fmt.Sprintf("❌ too many hosts (%d); max is %d", len(hosts), maxBatchHosts)), nil
			}
			timeout := timeoutOf(a, "timeout", 30)
			maxp := argInt(a, "max_parallel", 8)
			if maxp < 1 {
				maxp = 1
			}
			if maxp > 64 {
				maxp = 64
			}

			// Fixed worker pool: at most maxp goroutines, no per-host burst.
			results := make([]batchResult, len(hosts))
			jobs := make(chan int)
			var wg sync.WaitGroup
			workers := min(maxp, len(hosts))
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range jobs {
						results[i] = runBatchOne(ctx, cfg, hosts[i], command, timeout)
					}
				}()
			}
			for i := range hosts {
				jobs <- i
			}
			close(jobs)
			wg.Wait()

			var ok, failed int
			for _, r := range results {
				if r.Fail == "" {
					ok++
				} else {
					failed++
				}
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Batch complete: %d hosts, %d ok, %d failed\n\n", len(results), ok, failed)
			for _, r := range results {
				if r.Fail != "" {
					fmt.Fprintf(&b, "❌ %s — %s\n", r.Host, r.Fail)
					continue
				}
				mark := "✅"
				if r.Exit != 0 {
					mark = "⚠️"
				}
				fmt.Fprintf(&b, "%s %s — exit=%d\n%s\n", mark, r.Host, r.Exit, trimOutput(r.Out, 800))
			}
			return text(b.String()), nil
		})

	// --- monitoring (advertised by the original README, shipped for real) ----

	s.AddTool(
		mcp.NewTool("quick_system_info",
			mcp.WithDescription("Fast system overview: kernel (uname -a), uptime, root filesystem usage and memory. One-shot execution."),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 15)"), mcp.DefaultNumber(15)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			timeout := timeoutOf(a, "timeout", 15)
			return execOne(ctx, rcfg,
				"uname -a && uptime && df -h / && free -h", timeout), nil
		})

	s.AddTool(
		mcp.NewTool("network_info",
			mcp.WithDescription("Network configuration: interfaces with addresses (ip addr), routing table (ip route) and DNS resolvers (resolv.conf). One-shot execution."),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 15)"), mcp.DefaultNumber(15)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			timeout := timeoutOf(a, "timeout", 15)
			return execOne(ctx, rcfg,
				"ip addr show && ip route && echo '--- resolv.conf ---' && cat /etc/resolv.conf", timeout), nil
		})

	s.AddTool(
		mcp.NewTool("monitor_process",
			mcp.WithDescription("Find processes matching a name substring and show pid/owner/CPU/memory/uptime/command line (ps + grep). One-shot execution."),
			mcp.WithString("process_name", mcp.Required(), mcp.Description("Process name or substring to search for")),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 15)"), mcp.DefaultNumber(15)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			name := argStr(a, "process_name")
			if name == "" {
				return text("❌ process_name is required"), nil
			}
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			timeout := timeoutOf(a, "timeout", 15)
			command := fmt.Sprintf("ps -eo pid,ppid,user:12,%%cpu,%%mem,stat,etime,cmd | grep -F -- %s | grep -v grep", shellQuote(name))
			return execOne(ctx, rcfg, command, timeout), nil
		})

	// --- interactive sessions -----------------------------------------------

	s.AddTool(
		mcp.NewTool("create_interactive_session",
			mcp.WithDescription("Create a persistent interactive SSH shell session (PTY). Subsequent execute_interactive_command calls keep shell state such as cd and exported variables."),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithString("username", mcp.Description("Defaults to USERNAME env or root")),
			mcp.WithString("password", mcp.Description("Defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
			mcp.WithNumber("port", mcp.Description("Defaults to PORT env or 22")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			rcfg := resolve(cfg, argsOf(req))
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			if sessions.Get(rcfg.Host, rcfg.Port) != nil {
				return text(fmt.Sprintf("Interactive session already exists for %s. Session ID: %s:%d", rcfg.Host, rcfg.Host, rcfg.Port)), nil
			}
			s, err := sshx.OpenShell(rcfg.Host, rcfg.Port, authOf(rcfg))
			if err != nil {
				return text(fmt.Sprintf("Failed to create interactive session for %s: %v", rcfg.Host, err)), nil
			}
			sessions.Put(s, rcfg.Host, rcfg.Port)
			return text(fmt.Sprintf("Interactive session created for %s. Session ID: %s:%d", rcfg.Host, rcfg.Host, rcfg.Port)), nil
		})

	s.AddTool(
		mcp.NewTool("execute_interactive_command",
			mcp.WithDescription("Execute a command inside a persistent interactive session (state survives between calls). Creates the session on the fly when missing. Waits for the shell prompt or the timeout."),
			mcp.WithString("ip_address", mcp.Required(), mcp.Description("Session ID / host used in create_interactive_session")),
			mcp.WithString("command", mcp.Required(), mcp.Description("Command to run in the shell")),
			mcp.WithNumber("timeout", mcp.Description("Seconds to wait for the prompt (default 30)"), mcp.DefaultNumber(30)),
			mcp.WithString("username", mcp.Description("SSH username for auto-create; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password for auto-create; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content) for auto-create; defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file for auto-create; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
			mcp.WithNumber("port", mcp.Description("SSH port; defaults to PORT env (22)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			host, port := hostPort(argStr(a, "ip_address"), cfg)
			s := sessions.Get(host, port)
			if s == nil {
				// Original get_session auto-created on demand; keep that.
				rcfg := cfg.Resolve(host, port, argStr(a, "username"), argStr(a, "password"),
					argStr(a, "private_key"), argStr(a, "key_path"), argStr(a, "key_passphrase"))
				if err := rcfg.Validate(); err != nil {
					return text(fmt.Sprintf("No active session for %s and auto-create failed: %v", argStr(a, "ip_address"), err)), nil
				}
				ns, err := sshx.OpenShell(rcfg.Host, rcfg.Port, authOf(rcfg))
				if err != nil {
					return text(fmt.Sprintf("No active session for %s and auto-create failed: %v", argStr(a, "ip_address"), err)), nil
				}
				sessions.Put(ns, rcfg.Host, rcfg.Port)
				s = ns
			}
			command := argStr(a, "command")
			if command == "" {
				return text("❌ command is required"), nil
			}
			timeout := timeoutOf(a, "timeout", 30)
			output, err := s.ExecuteCommand(command, timeout)
			if err != nil {
				return text(fmt.Sprintf("Command execution failed: %v", err)), nil
			}
			return text(fmt.Sprintf("Command: %s\nOutput:\n%s", command, output)), nil
		})

	s.AddTool(
		mcp.NewTool("send_interactive_input",
			mcp.WithDescription("Send input lines to a running interactive command (password prompts, confirmations, etc.). Returns the response captured over the next 2 seconds."),
			mcp.WithString("ip_address", mcp.Required(), mcp.Description("Session ID / host")),
			mcp.WithString("input_text", mcp.Required(), mcp.Description("Input to send (a newline is appended)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			host, port := hostPort(argStr(a, "ip_address"), cfg)
			s := sessions.Get(host, port)
			if s == nil {
				return text(fmt.Sprintf("No active session for %s", argStr(a, "ip_address"))), nil
			}
			input := argStr(a, "input_text")
			if err := s.SendInput(input); err != nil {
				return text(fmt.Sprintf("Command execution failed: %v", err)), nil
			}
			output := s.ReadNewOutput(2 * time.Second)
			return sendInputResult(input, output), nil
		})

	s.AddTool(
		mcp.NewTool("get_real_time_output",
			mcp.WithDescription("Read fresh output from an interactive session, waiting up to `duration` seconds (default 5). Consumes the output read."),
			mcp.WithString("ip_address", mcp.Required(), mcp.Description("Session ID / host")),
			mcp.WithNumber("duration", mcp.Description("Seconds to wait (default 5)"), mcp.DefaultNumber(5)),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			host, port := hostPort(argStr(a, "ip_address"), cfg)
			s := sessions.Get(host, port)
			if s == nil {
				return text(fmt.Sprintf("No active session for %s", argStr(a, "ip_address"))), nil
			}
			secs := argInt(a, "duration", 5)
			if secs < 1 {
				secs = 5
			}
			if secs > 60 {
				secs = 60
			}
			duration := time.Duration(secs) * time.Second
			output := s.ReadNewOutput(duration)
			return text(fmt.Sprintf("Real-time output (%ds):\n%s", int(duration.Seconds()), output)), nil
		})

	s.AddTool(
		mcp.NewTool("list_active_sessions",
			mcp.WithDescription("List all active interactive SSH sessions."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			info := sessions.Snapshot()
			if len(info) == 0 {
				return text("No active sessions"), nil
			}
			var b strings.Builder
			b.WriteString("Active Sessions:\n")
			for _, it := range info {
				fmt.Fprintf(&b, "- %s: Connected (Created: %s)\n", it.Key, it.Created.Format("2006-01-02 15:04:05"))
			}
			return text(b.String()), nil
		})

	s.AddTool(
		mcp.NewTool("close_session",
			mcp.WithDescription("Close an interactive SSH session."),
			mcp.WithString("ip_address", mcp.Required(), mcp.Description("Session ID / host")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			host, port := hostPort(argStr(a, "ip_address"), cfg)
			if sessions.Delete(host, port) {
				return text(fmt.Sprintf("Session for %s closed", argStr(a, "ip_address"))), nil
			}
			return text(fmt.Sprintf("No active session for %s", argStr(a, "ip_address"))), nil
		})

	// --- files ---------------------------------------------------------------

	s.AddTool(
		mcp.NewTool("file_operations",
			mcp.WithDescription("Remote file operations: read, write, create, list, exists. read/write/create use SFTP (binary-safe); list runs `ls -la`."),
			mcp.WithString("operation", mcp.Required(), mcp.Description("One of: read, write, create, list, exists")),
			mcp.WithString("path", mcp.Required(), mcp.Description("Absolute remote path")),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithString("content", mcp.Description("File content for write/create")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before a list operation is killed (default 30)"), mcp.DefaultNumber(30)),
			mcp.WithString("username", mcp.Description("SSH username; defaults to USERNAME env")),
			mcp.WithString("password", mcp.Description("SSH password; defaults to PASSWORD env")),
			mcp.WithString("private_key", mcp.Description("SSH private key (PEM content); defaults to PRIVATE_KEY env")),
			mcp.WithString("key_path", mcp.Description("Path to an SSH private key file on the machine running this server; defaults to KEY_PATH env")),
			mcp.WithString("key_passphrase", mcp.Description("Passphrase for the private key, if encrypted")),
			mcp.WithNumber("port", mcp.Description("SSH port; defaults to PORT env (22)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			op := argStr(a, "operation")
			path := argStr(a, "path")
			if path == "" {
				return text("❌ path is required"), nil
			}
			content := argStr(a, "content")

			fctx, cancel := context.WithTimeout(ctx, timeoutOf(a, "timeout", 30)+5*time.Second)
			defer cancel()
			client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
			if err != nil {
				return text(fmt.Sprintf("File operation failed: %v", err)), nil
			}
			defer client.Close()

			switch op {
			case "read":
				data, err := sshx.ReadFile(client, path, maxReadBytes)
				if err != nil {
					return text(fmt.Sprintf("File operation failed: %v", err)), nil
				}
				if len(data) > 3000 {
					data = string(sshx.ValidUTF8Prefix([]byte(data[:3000]))) + "..."
				}
				return text(data), nil
			case "write", "create":
				if content == "" {
					return text("❌ content is required for write/create"), nil
				}
				if err := sshx.WriteFile(client, path, content); err != nil {
					return text(fmt.Sprintf("File operation failed: %v", err)), nil
				}
				if op == "write" {
					return text("File written to: " + path), nil
				}
				return text("File created at: " + path), nil
			case "list":
				res, err := sshx.Run(fctx, client, "ls -la "+shellQuote(path))
				if err != nil {
					return text(fmt.Sprintf("File operation failed: %v\n%s%s", err, res.Stdout, res.Stderr)), nil
				}
				return text(res.Stdout), nil
			case "exists":
				ok, err := sshx.FileExists(client, path)
				if err != nil {
					return text(fmt.Sprintf("File operation failed: %v", err)), nil
				}
				if ok {
					return text("EXISTS"), nil
				}
				return text("NOT_EXISTS"), nil
			default:
				return text("Supported operations: read, write, create, list, exists"), nil
			}
		})
}

// --- helpers -------------------------------------------------------------

// argsOf extracts the arguments map from a CallToolRequest. mcp-go v1.x types
// Params.Arguments as any, so the assertion lives here in one place.
func argsOf(req mcp.CallToolRequest) map[string]any {
	if m, ok := req.Params.Arguments.(map[string]any); ok {
		return m
	}
	return nil
}

// decodeLocal decodes console output: valid UTF-8 passes through, otherwise
// (e.g. Windows ping emits GBK) it falls back to GB18030.
func decodeLocal(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	if dec, err := simplifiedchinese.GB18030.NewDecoder().String(s); err == nil {
		return dec
	}
	return s
}

// byteBuf accumulates raw output bytes so encoding can be decided later.
type byteBuf struct{ b []byte }

func (w *byteBuf) Write(p []byte) (int, error) {
	w.b = append(w.b, p...)
	return len(p), nil
}

func (w *byteBuf) String() string { return string(w.b) }

func text(s string) *mcp.CallToolResult {
	return mcp.NewToolResultText(s)
}

// sendInputResult never echoes input_text back: it commonly carries passwords
// or confirmation tokens for interactive prompts.
func sendInputResult(input, output string) *mcp.CallToolResult {
	return text(fmt.Sprintf("Input sent (%d characters)\nResponse:\n%s", len([]rune(input)), output))
}

func errNote(stderr string) string {
	if stderr == "" {
		return ""
	}
	return "\nError:\n" + stderr + "\n"
}

// resolve merges per-call arguments onto the default config (host, port,
// credentials and key material).
func resolve(cfg config.Config, args map[string]any) config.Config {
	return cfg.Resolve(
		argStr(args, "ip_address"),
		argInt(args, "port", 0),
		argStr(args, "username"),
		argStr(args, "password"),
		argStr(args, "private_key"),
		argStr(args, "key_path"),
		argStr(args, "key_passphrase"),
	)
}

// hostPort normalises a session key ("192.168.0.123", "192.168.0.123:22",
// "[::1]:2222" or a bare IPv6 address like "::1").
func hostPort(v string, cfg config.Config) (string, int) {
	v = strings.TrimSpace(v)
	if v == "" {
		return cfg.Host, cfg.Port
	}
	if h, p, err := net.SplitHostPort(v); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			return strings.Trim(h, "[]"), n
		}
	}
	if net.ParseIP(v) != nil {
		return v, cfg.Port
	}
	return v, cfg.Port
}

// validatePingHost rejects option-like or metacharacter-bearing host strings
// before passing them as an argv element to the system ping binary.
func validatePingHost(host string) error {
	host = strings.TrimSpace(host)
	if net.ParseIP(host) != nil {
		return nil
	}
	if len(host) > 253 || !pingHostRe.MatchString(host) {
		return fmt.Errorf("invalid host %q: expected a hostname or IP address", host)
	}
	return nil
}

// timeoutOf returns a clamped timeout from a tool's timeout argument.
func timeoutOf(args map[string]any, key string, defSec int) time.Duration {
	secs := argInt(args, key, defSec)
	if secs < 1 {
		secs = defSec
	}
	if secs > maxCommandSecs {
		secs = maxCommandSecs
	}
	return time.Duration(secs) * time.Second
}

// shellQuote single-quotes a path for shell use.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// execOne is the shared one-shot executor for the monitoring tools: dial,
// run, and render exit code / stdout / stderr in the standard wording.
func execOne(ctx context.Context, rcfg config.Config, command string, timeout time.Duration) *mcp.CallToolResult {
	cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()

	client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
	if err != nil {
		return text(fmt.Sprintf("Command execution failed: %v", err))
	}
	defer client.Close()
	res, err := sshx.Run(cctx, client, command)
	if err != nil {
		return text(fmt.Sprintf("Command execution failed: %v\n%s%s", err, res.Stdout, res.Stderr))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Exit code: %d\n", res.ExitCode)
	if res.Stdout != "" {
		fmt.Fprintf(&b, "Output:\n%s\n", res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprintf(&b, "Error:\n%s\n", res.Stderr)
	}
	return text(b.String())
}

// --- batch ----------------------------------------------------------------

type batchHost struct {
	IP            string
	Port          int
	Username      string
	Password      string
	PrivateKey    string
	KeyPath       string
	KeyPassphrase string
}

type batchResult struct {
	Host string // ip:port as shown to the user
	Exit int
	Out  string
	Fail string // non-empty means the whole host call failed
}

// parseHosts decodes the hosts argument array. Entries are validated lazily
// in runBatchOne (which falls back to env defaults).
func parseHosts(v any) ([]batchHost, error) {
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("expected an array of host objects")
	}
	out := make([]batchHost, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("hosts[%d] is not an object", i)
		}
		ip := argStr(m, "ip_address")
		if ip == "" {
			return nil, fmt.Errorf("hosts[%d].ip_address is empty", i)
		}
		out = append(out, batchHost{
			IP:            ip,
			Port:          argInt(m, "port", 0),
			Username:      argStr(m, "username"),
			Password:      argStr(m, "password"),
			PrivateKey:    argStr(m, "private_key"),
			KeyPath:       argStr(m, "key_path"),
			KeyPassphrase: argStr(m, "key_passphrase"),
		})
	}
	return out, nil
}

// runBatchOne executes the command on one host, with per-host credentials
// falling back to the env defaults. Never panics upward: all failures land in
// batchResult.Fail so one dead host cannot poison the batch.
func runBatchOne(ctx context.Context, cfg config.Config, h batchHost, command string, timeout time.Duration) batchResult {
	rcfg := cfg.Resolve(h.IP, h.Port, h.Username, h.Password, h.PrivateKey, h.KeyPath, h.KeyPassphrase)
	label := fmt.Sprintf("%s:%d", rcfg.Host, rcfg.Port)
	if err := rcfg.Validate(); err != nil {
		return batchResult{Host: label, Fail: err.Error()}
	}
	cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
	defer cancel()

	client, err := sshx.Dial(rcfg.Host, rcfg.Port, authOf(rcfg))
	if err != nil {
		return batchResult{Host: label, Fail: "dial: " + err.Error()}
	}
	defer client.Close()

	res, err := sshx.Run(cctx, client, command)
	if err != nil {
		return batchResult{Host: label, Fail: err.Error(), Out: res.Stdout + res.Stderr}
	}
	out := res.Stdout
	if res.Stderr != "" {
		out += "\n[stderr] " + res.Stderr
	}
	return batchResult{Host: label, Exit: res.ExitCode, Out: out}
}

func trimOutput(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	cut := string(sshx.ValidUTF8Prefix([]byte(s[:max])))
	return cut + fmt.Sprintf("\n… (truncated, %d total bytes)", len(s))
}

func argStr(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key]; ok {
		switch t := v.(type) {
		case string:
			return t
		case fmt.Stringer:
			return t.String()
		case float64:
			if t == float64(int64(t)) {
				return strconv.FormatInt(int64(t), 10)
			}
			return strconv.FormatFloat(t, 'f', -1, 64)
		case bool:
			return strconv.FormatBool(t)
		}
	}
	return ""
}

func argInt(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}
