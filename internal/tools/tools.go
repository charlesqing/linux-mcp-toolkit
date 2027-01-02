// Package tools registers the MCP tools: the Go port of the Python
// linux-mcp-toolkit v1.0.16 (main.py) plus the tools its README advertised
// but never shipped (quick_system_info, network_info, monitor_process) and
// execute_batch. Tool names, arguments and output wording follow the original
// so existing workflows keep working; file writes moved from `echo > path` to
// SFTP and session output detection was tightened.
package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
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
	"golang.org/x/crypto/ssh"
	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/charlesqing/linux-mcp-toolkit/internal/config"
	"github.com/charlesqing/linux-mcp-toolkit/internal/sshx"
)

const (
	maxReadBytes   = 1 << 20 // SFTP read cap for file_operations read
	maxBatchHosts  = 256     // upper bound for one execute_batch call
	maxCommandSecs = 300     // upper bound for explicit foreground timeout arguments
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
func RegisterAll(s *server.MCPServer, cfg config.Config, sessions *sshx.Manager, tasks *TaskManager, pool *sshx.Pool) {
	if pool == nil {
		pool = sshx.NewPool()
	}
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
			mcp.WithDescription("Execute a single Linux command over a pooled SSH connection (non-interactive). Returns exit code, stdout and stderr (both in text and in structuredContent). Set background=true for long-running jobs (builds, downloads, migrations): returns a task_id immediately; poll with task_status."),
			mcp.WithString("command", mcp.Required(), mcp.Description("Command line to execute")),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithNumber("timeout", mcp.Description("Seconds before the command is killed (default 30 foreground / 1800 background, max 7200 background)"), mcp.DefaultNumber(30)),
			mcp.WithBoolean("background", mcp.Description("Detach the command and return a task_id instead of waiting (default false)")),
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
			command := argStr(a, "command")
			if command == "" {
				return text("❌ command is required"), nil
			}
			if argBool(a, "background") {
				limit := taskTimeoutOf(a, 1800)
				t := tasks.Start(rcfg, command, limit)
				return text(fmt.Sprintf("Task started: %s\nHost: %s:%d\nCommand: %s\nPoll with task_status(task_id=%q, offset=0).",
					t.ID, rcfg.Host, rcfg.Port, command, t.ID)), nil
			}
			timeout := timeoutOf(a, "timeout", 30)
			return pooledExec(ctx, pool, rcfg, command, timeout), nil
		})

	s.AddTool(
		mcp.NewTool("task_status",
			mcp.WithDescription("Poll or stop a background task created by execute_command(background=true). Pass task_id=\"*\" to list all retained task IDs."),
			mcp.WithString("task_id", mcp.Required(), mcp.Description("Task ID returned by execute_command, or \"*\" to list tasks")),
			mcp.WithNumber("offset", mcp.Description("Byte offset to resume output from (default 0)"), mcp.DefaultNumber(0)),
			mcp.WithNumber("max_bytes", mcp.Description("Max output bytes to return (default 3000, max 65536)"), mcp.DefaultNumber(3000)),
			mcp.WithBoolean("stop", mcp.Description("Cancel a running task (default false)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			a := argsOf(req)
			id := argStr(a, "task_id")
			if id == "*" || id == "" {
				ids := tasks.IDs()
				if len(ids) == 0 {
					return text("No background tasks"), nil
				}
				return text("Background tasks:\n- " + strings.Join(ids, "\n- ")), nil
			}
			if argBool(a, "stop") {
				if !tasks.Stop(id) {
					return text("Unknown task: " + id), nil
				}
			}
			snap, ok := tasks.Snapshot(id, int64(argInt(a, "offset", 0)), int64(argInt(a, "max_bytes", 3000)))
			if !ok {
				return text("Unknown task: " + id), nil
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Task: %s\nStatus: %s\nExit code: %d\nHost: %s\nCommand: %s\n",
				snap.ID, snap.Status, snap.ExitCode, snap.Host, snap.Command)
			if snap.Err != "" {
				fmt.Fprintf(&b, "Error: %s\n", snap.Err)
			}
			if snap.Truncated {
				fmt.Fprintf(&b, "Output (buffer capped at %d bytes):\n", maxTaskOutput)
			} else {
				fmt.Fprintf(&b, "Output (bytes %d-%d of %d):\n", offsetOf(a), snap.NextOff, snap.Total)
			}
			b.WriteString(snap.Output)
			if snap.NextOff < snap.Total {
				fmt.Fprintf(&b, "\n… (more output; poll with offset=%d)", snap.NextOff)
			}
			return text(b.String()), nil
		})

	s.AddTool(
		mcp.NewTool("service_control",
			mcp.WithDescription("Control a systemd service (systemctl start/stop/restart/status/enable/disable/reload, daemon-reload, or logs via journalctl -u) and return its output as text plus structuredContent."),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithString("service", mcp.Description("Service unit name, e.g. nginx (required for every action except daemon-reload)")),
			mcp.WithString("action", mcp.Required(), mcp.Description("One of: start, stop, restart, status, enable, disable, reload, daemon-reload, logs")),
			mcp.WithNumber("lines", mcp.Description("Number of journal lines for action=logs (default 100, max 1000)"), mcp.DefaultNumber(100)),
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
			command, err := buildServiceCommand(argStr(a, "action"), argStr(a, "service"), argInt(a, "lines", 100))
			if err != nil {
				return text("❌ " + err.Error()), nil
			}
			rcfg := resolve(cfg, a)
			if err := rcfg.Validate(); err != nil {
				return text("❌ " + err.Error()), nil
			}
			return pooledExec(ctx, pool, rcfg, command, timeoutOf(a, "timeout", 30)), nil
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
						results[i] = runBatchOne(ctx, pool, cfg, hosts[i], command, timeout)
					}
				}()
			}
			for i := range hosts {
				jobs <- i
			}
			close(jobs)
			wg.Wait()

			var ok, failed int
			items := make([]map[string]any, 0, len(results))
			for _, r := range results {
				if r.Fail == "" {
					ok++
				} else {
					failed++
				}
				items = append(items, map[string]any{
					"host":      r.Host,
					"exit_code": r.Exit,
					"stdout":    r.Stdout,
					"stderr":    r.Stderr,
					"error":     r.Fail,
				})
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
			return mcp.NewToolResultStructured(map[string]any{
				"total": len(results), "ok": ok, "failed": failed, "results": items,
			}, b.String()), nil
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
			return pooledExec(ctx, pool, rcfg,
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
			return pooledExec(ctx, pool, rcfg,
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
			return pooledExec(ctx, pool, rcfg, command, timeout), nil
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
			mcp.WithDescription(`Remote file operations: read, write, create, list, exists. Transfers use SFTP with atomic replace (temp file + rename), so interrupted writes never leave a truncated target. For text use content; for binary use content_base64 or local_path (streamed from the MCP server's own filesystem, never entering the LLM context). write/create accept mode (octal, e.g. "0755" or "0640") and backup (true renames the old file to path+".bak"). read accepts offset, max_bytes and encoding ("utf8" or "base64").`),
			mcp.WithString("operation", mcp.Required(), mcp.Description("One of: read, write, create, list, exists")),
			mcp.WithString("path", mcp.Required(), mcp.Description("Absolute remote path")),
			mcp.WithString("ip_address", mcp.Description("Target host; defaults to HOST env")),
			mcp.WithString("content", mcp.Description("UTF-8 text content for write/create (mutually exclusive with content_base64 and local_path)")),
			mcp.WithString("content_base64", mcp.Description("Base64-encoded binary content for write/create (for files too large or non-UTF-8 for content)")),
			mcp.WithString("local_path", mcp.Description("Path to a file on the machine running this MCP server; streamed directly to the remote path via SFTP")),
			mcp.WithString("mode", mcp.Description("Octal file permissions, e.g. \"0640\" for secrets, \"0755\" for executables")),
			mcp.WithBoolean("backup", mcp.Description("Rename an existing destination to path+\".bak\" before atomic replacement (default false)")),
			mcp.WithNumber("offset", mcp.Description("Byte offset for read (default 0)"), mcp.DefaultNumber(0)),
			mcp.WithNumber("max_bytes", mcp.Description("Max bytes for read (default 3000, max 1048576)"), mcp.DefaultNumber(3000)),
			mcp.WithString("encoding", mcp.Description("Read encoding: \"utf8\" (default) or \"base64\" for binary inspection")),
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
			b64 := argStr(a, "content_base64")
			localPath := argStr(a, "local_path")
			if op == "write" || op == "create" {
				sources := 0
				for _, s := range []string{content, b64, localPath} {
					if s != "" {
						sources++
					}
				}
				if sources == 0 {
					return text("❌ one of content, content_base64 or local_path is required for write/create"), nil
				}
				if sources > 1 {
					return text("❌ content, content_base64 and local_path are mutually exclusive"), nil
				}
			}
			mode, err := parseFileMode(argStr(a, "mode"))
			if err != nil {
				return text("❌ " + err.Error()), nil
			}
			opts := sshx.WriteOptions{Mode: mode, Backup: argBool(a, "backup")}
			offset := int64(argInt(a, "offset", 0))
			maxBytes := int64(argInt(a, "max_bytes", 3000))
			if maxBytes < 1 {
				maxBytes = 3000
			}
			if maxBytes > maxReadBytes {
				maxBytes = maxReadBytes
			}
			encoding := argStr(a, "encoding")
			if encoding == "" {
				encoding = "utf8"
			}
			if encoding != "utf8" && encoding != "base64" {
				return text("❌ encoding must be \"utf8\" or \"base64\""), nil
			}

			res := pooledDo(ctx, pool, rcfg, func(client *ssh.Client) (*mcp.CallToolResult, error) {
				switch op {
				case "read":
					data, err := sshx.ReadFileRange(client, path, offset, maxBytes+1)
					if err != nil {
						return nil, err
					}
					more := int64(len(data)) > maxBytes
					if more {
						data = data[:maxBytes]
					}
					if encoding == "base64" {
						return text(base64.StdEncoding.EncodeToString(data)), nil
					}
					out := string(sshx.ValidUTF8Prefix(data))
					if more {
						out += fmt.Sprintf("\n… (truncated at %d bytes; poll with offset=%d)", maxBytes, offset+maxBytes)
					}
					return text(out), nil
				case "write", "create":
					var msg string
					switch {
					case localPath != "":
						n, err := sshx.UploadLocalFile(client, localPath, path, opts)
						if err != nil {
							return nil, err
						}
						msg = fmt.Sprintf("File uploaded (%d bytes) from %s to: %s", n, localPath, path)
					case b64 != "":
						data, err := base64.StdEncoding.DecodeString(b64)
						if err != nil {
							return text("❌ invalid content_base64: " + err.Error()), nil
						}
						if err := sshx.WriteFileBytes(client, path, data, opts); err != nil {
							return nil, err
						}
						msg = fmt.Sprintf("File written (%d bytes) to: %s", len(data), path)
					default:
						if err := sshx.WriteFileBytes(client, path, []byte(content), opts); err != nil {
							return nil, err
						}
						msg = "File written to: " + path
					}
					if op == "create" {
						msg = strings.Replace(msg, "File written", "File created", 1)
					}
					return text(msg), nil
				case "list":
					fctx, cancel := context.WithTimeout(ctx, timeoutOf(a, "timeout", 30)+5*time.Second)
					defer cancel()
					r, err := sshx.Run(fctx, client, "ls -la "+shellQuote(path))
					if err != nil {
						if sshx.IsRetryableConnError(err) {
							return nil, err
						}
						return text(fmt.Sprintf("File operation failed: %v\n%s%s", err, r.Stdout, r.Stderr)), nil
					}
					return text(r.Stdout), nil
				case "exists":
					ok, err := sshx.FileExists(client, path)
					if err != nil {
						return nil, err
					}
					if ok {
						return text("EXISTS"), nil
					}
					return text("NOT_EXISTS"), nil
				default:
					return text("Supported operations: read, write, create, list, exists"), nil
				}
			})
			return res, nil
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

// renderExecResult formats exit code, stdout and stderr in the standard wording
// and mirrors them into structuredContent for machine consumers.
func renderExecResult(res sshx.ExecResult) *mcp.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "Exit code: %d\n", res.ExitCode)
	if res.Stdout != "" {
		fmt.Fprintf(&b, "Output:\n%s\n", res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprintf(&b, "Error:\n%s\n", res.Stderr)
	}
	return mcp.NewToolResultStructured(map[string]any{
		"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr,
	}, b.String())
}

// execErrorResult reports a transport/timeout failure without losing the
// partial stdout/stderr already produced.
func execErrorResult(msg string, exitCode int, stdout, stderr string) *mcp.CallToolResult {
	return mcp.NewToolResultStructured(map[string]any{
		"exit_code": exitCode, "stdout": stdout, "stderr": stderr, "error": msg,
	}, "Command execution failed: "+msg)
}

// pooledExec runs a command over the connection pool and retries once on a
// stale transport link.
func pooledExec(ctx context.Context, pool *sshx.Pool, rcfg config.Config, command string, timeout time.Duration) *mcp.CallToolResult {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		client, _, err := pool.Get(rcfg.Host, rcfg.Port, authOf(rcfg))
		if err != nil {
			return execErrorResult(err.Error(), -1, "", "")
		}
		cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
		res, runErr := sshx.Run(cctx, client, command)
		cancel()
		if runErr != nil {
			if attempt == 0 && sshx.IsRetryableConnError(runErr) {
				pool.Invalidate(rcfg.Host, rcfg.Port, authOf(rcfg), client)
				lastErr = runErr
				continue
			}
			msg := fmt.Sprintf("%v\n%s%s", runErr, res.Stdout, res.Stderr)
			return execErrorResult(msg, -1, res.Stdout, res.Stderr)
		}
		return renderExecResult(res)
	}
	return execErrorResult(lastErr.Error(), -1, "", "")
}

// pooledDo runs an arbitrary (non-command) operation such as SFTP file access
// over the pool with the same one-retry stale-link handling.
func pooledDo(ctx context.Context, pool *sshx.Pool, rcfg config.Config, fn func(client *ssh.Client) (*mcp.CallToolResult, error)) *mcp.CallToolResult {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		client, _, err := pool.Get(rcfg.Host, rcfg.Port, authOf(rcfg))
		if err != nil {
			return text(fmt.Sprintf("File operation failed: %v", err))
		}
		res, err := fn(client)
		if err == nil {
			return res
		}
		lastErr = err
		if attempt == 0 && sshx.IsRetryableConnError(err) {
			pool.Invalidate(rcfg.Host, rcfg.Port, authOf(rcfg), client)
			continue
		}
		break
	}
	return text(fmt.Sprintf("File operation failed: %v", lastErr))
}

// buildServiceCommand validates service_control arguments and renders the
// shell command. Pure function so unit, action and line limits are testable.
func buildServiceCommand(action, service string, lines int) (string, error) {
	switch action {
	case "start", "stop", "restart", "status", "enable", "disable", "reload", "daemon-reload", "logs":
	default:
		return "", fmt.Errorf("invalid action %q: supported [start stop restart status enable disable reload daemon-reload logs]", action)
	}
	if action == "daemon-reload" {
		return "systemctl daemon-reload", nil
	}
	if service == "" {
		return "", fmt.Errorf("service is required")
	}
	if !serviceNameRe.MatchString(service) {
		return "", fmt.Errorf("invalid systemd unit name: %q", service)
	}
	if action == "logs" {
		if lines < 1 {
			lines = 100
		}
		if lines > 1000 {
			lines = 1000
		}
		// SYSTEMD_COLORS=0 instead of --no-color: systemd <253 does not know that flag.
		return fmt.Sprintf("SYSTEMD_COLORS=0 journalctl -u %s -n %d --no-pager", shellQuote(service), lines), nil
	}
	return fmt.Sprintf("systemctl %s %s", action, shellQuote(service)), nil
}

// parseFileMode accepts an octal permissions string such as "0640" or "0755".
func parseFileMode(s string) (os.FileMode, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil || v > 0777 {
		return 0, fmt.Errorf("invalid mode %q: expected octal permissions like 0640 or 0755", s)
	}
	return os.FileMode(v), nil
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

// taskTimeoutOf allows longer limits for detached background tasks.
func taskTimeoutOf(args map[string]any, defSec int) time.Duration {
	secs := argInt(args, "timeout", defSec)
	if secs < 1 {
		secs = defSec
	}
	if secs > maxTaskSecs {
		secs = maxTaskSecs
	}
	return time.Duration(secs) * time.Second
}

func argBool(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

func offsetOf(args map[string]any) int64 {
	n := int64(argInt(args, "offset", 0))
	if n < 0 {
		return 0
	}
	return n
}

// shellQuote single-quotes a path for shell use.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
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
	Host   string // ip:port as shown to the user
	Exit   int
	Out    string
	Stdout string
	Stderr string
	Fail   string // non-empty means the whole host call failed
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
func runBatchOne(ctx context.Context, pool *sshx.Pool, cfg config.Config, h batchHost, command string, timeout time.Duration) batchResult {
	rcfg := cfg.Resolve(h.IP, h.Port, h.Username, h.Password, h.PrivateKey, h.KeyPath, h.KeyPassphrase)
	label := fmt.Sprintf("%s:%d", rcfg.Host, rcfg.Port)
	if err := rcfg.Validate(); err != nil {
		return batchResult{Host: label, Exit: -1, Fail: err.Error()}
	}
	for attempt := 0; attempt < 2; attempt++ {
		client, _, err := pool.Get(rcfg.Host, rcfg.Port, authOf(rcfg))
		if err != nil {
			if attempt == 0 && sshx.IsRetryableConnError(err) {
				continue
			}
			return batchResult{Host: label, Exit: -1, Fail: "dial: " + err.Error()}
		}
		cctx, cancel := context.WithTimeout(ctx, timeout+5*time.Second)
		res, runErr := sshx.Run(cctx, client, command)
		cancel()
		if runErr != nil {
			if attempt == 0 && sshx.IsRetryableConnError(runErr) {
				pool.Invalidate(rcfg.Host, rcfg.Port, authOf(rcfg), client)
				continue
			}
			return batchResult{Host: label, Exit: -1, Fail: runErr.Error(), Out: res.Stdout + res.Stderr,
				Stdout: res.Stdout, Stderr: res.Stderr}
		}
		out := res.Stdout
		if res.Stderr != "" {
			out += "\n[stderr] " + res.Stderr
		}
		return batchResult{Host: label, Exit: res.ExitCode, Out: out, Stdout: res.Stdout, Stderr: res.Stderr}
	}
	return batchResult{Host: label, Exit: -1, Fail: "dial failed"}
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
