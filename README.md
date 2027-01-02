# linux-mcp-toolkit (Go)

[![Docs](https://img.shields.io/badge/docs-GitHub_Pages-2ea043?logo=github&logoColor=white)](https://charlesqing.github.io/linux-mcp-toolkit/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/charlesqing/linux-mcp-toolkit)](https://github.com/charlesqing/linux-mcp-toolkit/releases)

English | [简体中文](README.zh-CN.md)

A Linux host management [Model Context Protocol](https://modelcontextprotocol.io/) server in Go, built on [mark3labs/mcp-go](https://github.com/mark3labs/mcp-go) and [x/crypto/ssh](https://pkg.go.dev/golang.org/x/crypto/ssh). Ported from the PyPI package `linux-mcp-toolkit` v1.0.16 (Python FastMCP + paramiko); the Python original is kept in [`legacy-python/`](legacy-python/) for reference.

**A single static binary. Zero runtime dependencies. Manages one host or a whole fleet.**

## Features

- 16 tools: one-shot and **detached background** command execution, systemd control, persistent PTY interactive sessions, atomic SFTP file operations (including streaming binary upload), cross-platform ping, **`execute_batch`** for concurrent multi-host execution, plus the three monitoring tools the original README advertised but never shipped (`quick_system_info`, `network_info`, `monitor_process`).
- **One binary, two transports**: `linux-mcp-toolkit` runs over stdio by default; the `http` subcommand starts Streamable HTTP with Bearer auth.
- **Heterogeneous credentials**: the tools that open an SSH connection accept `ip_address / username / password` overrides (plus `port` on most of them) falling back to env defaults — one instance manages many hosts with different accounts. **Password and private-key auth both work** (`private_key` / `key_path` / `key_passphrase` per call, or `PRIVATE_KEY` / `KEY_PATH` / `KEY_PASSPHRASE` env), and can be combined.
- **Batch execution**: `execute_batch` runs the same command on a host list concurrently (default 8 workers, max 64) and aggregates a per-host ✅/⚠️/❌ table; a single host failure never affects the rest.
- **Pooled connections & structured results**: one-shot commands reuse credential-keyed SSH connections (2 min idle TTL, 64-connection cap, automatic reconnect on a dropped link), and `execute_command` / `service_control` / `execute_batch` return machine-readable `structuredContent` (`exit_code`, `stdout`, `stderr`, `results[]`) next to the text output.
- Secure HTTP daemon: fail-closed auth (non-loopback binds refuse to start without a token), constant-time token comparison, `/healthz` probe, graceful shutdown.
- Sessions are keyed by `ip:port`, so multiple ports on the same host coexist; interactive sessions auto-create on first use.

## Quick start

**Prebuilt binaries are published on the [Releases page](https://github.com/charlesqing/linux-mcp-toolkit/releases/latest)** for Linux (amd64/arm64), macOS (amd64/arm64) and Windows (amd64) — download, `chmod +x`, and run; each archive includes `.env.example` and a systemd unit example.

Or build from source:

```bash
git clone https://github.com/charlesqing/linux-mcp-toolkit.git
cd linux-mcp-toolkit

go build -trimpath \
  -ldflags "-s -w -X github.com/charlesqing/linux-mcp-toolkit/internal/version.PackageVersion=v1.3.0" \
  -o dist/linux-mcp-toolkit ./cmd/linux-mcp-toolkit
./dist/linux-mcp-toolkit --version   # linux-mcp-toolkit v1.3.0
```

The version string is injected at build time. The release pipeline passes the **tag name** (`v1.3.0`) verbatim, so `--version` always matches the tag you downloaded — keep the `v` prefix in your own builds if you want the same output.

## Deployment

The same binary supports both transports — pick one based on your client:

- **stdio**: the MCP client launches the binary directly. Best for local clients (WorkBuddy, Claude Desktop, Cursor, Cline, etc.). No network exposure.
- **Streamable HTTP**: the binary runs as an HTTP service on a jump host and clients connect to `http://host:port/mcp`. Best for shared/remote deployments and for managing a fleet of hosts — the service dials SSH from one place.

### 1. stdio mode (local MCP clients)

Point the MCP client at the binary — whatever your platform is (Linux, macOS or Windows; no `.exe` required in the config):

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "command": "/opt/linux-mcp/linux-mcp-toolkit",
      "env": {
        "HOST": "192.168.0.123",
        "PORT": "22",
        "USERNAME": "root",
        "PASSWORD": "replace-with-your-password"
      }
    }
  }
}
```

Precedence: explicit tool arguments > environment variables > defaults, same as the Python original.

### 2. Streamable HTTP mode (shared daemon / fleet management)

Start the service with the `http` subcommand:

```bash
HOST=192.168.0.123 USERNAME=root PASSWORD=... \
LMT_HTTP_TOKEN=$(openssl rand -hex 32) \
  linux-mcp-toolkit http --host 0.0.0.0 --port 9210 --stateless
```

Then configure the URL and auth header in any client that supports Streamable HTTP:

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "url": "http://your-jump-host:9210/mcp",
      "headers": { "Authorization": "Bearer <LMT_HTTP_TOKEN>" }
    }
  }
}
```

Common flags and variables: `--host` (default `127.0.0.1`), `--port` (default `9210`), `--path` (default `/mcp`), `--token`, `--stateless`; `--help` prints the same summary and `--version` prints the build version.

| Flag | Env fallback | Default |
|---|---|---|
| `--host` | `LMT_HTTP_HOST` | `127.0.0.1` |
| `--port` | `LMT_HTTP_PORT` | `9210` |
| `--path` | `LMT_HTTP_PATH` | `/mcp` |
| `--token` | `LMT_HTTP_TOKEN` | — (mandatory for non-loopback binds) |
| `--stateless` | — (flag only) | `false` |

Endpoints: `POST /mcp`, `GET /healthz`.

Security posture (modeled after [docmost-mcp-server](https://github.com/charlesqing/docmost-mcp-server)):

- **Fail closed**: non-loopback bind without a token → startup refused.
- Bearer token compared in constant time (SHA-256 digest; length never leaks).
- Cross-origin `Origin` headers that do not match `Host` are rejected (403), blocking browser-based DNS-rebinding / CSRF-style calls.
- Token-less loopback binds reject proxied requests carrying `X-Forwarded-For`.
- **SSH host key verification**: keys in `known_hosts` are checked on every connection and a changed key is always refused; unknown hosts use TOFU (or strict mode with `LMT_STRICT_HOST_KEY=1`).
- `/healthz` is public for probes; graceful shutdown (SIGINT/SIGTERM, 15s grace).
- `--stateless`: no `Mcp-Session-Id` tracking; each request is independent — fits multi-client and non-sticky load balancers.

### 3. Linux server (systemd)

The shipped `deploy/linux-mcp-toolkit.service` unit runs the HTTP daemon under a non-root user with hardening (`NoNewPrivileges`, `ProtectSystem=strict`, `PrivateTmp`). Keep the credentials and `LMT_HTTP_TOKEN` in an `EnvironmentFile` with `chmod 600` — never in the unit's `Environment=` (any local user can read it via `systemctl cat`).

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now linux-mcp-toolkit
curl -s http://127.0.0.1:9210/healthz
```

> **Sandbox — `ProtectSystem=strict` makes `/opt/linux-mcp` read-only.** The shipped unit therefore adds `ReadWritePaths=/opt/linux-mcp`: without it the service cannot write its `known_hosts` file, so newly learned host keys are pinned **in memory only** and are re-learned (TOFU) after every restart — a rotated host key would then be accepted silently. The same writable directory is where you stage files for `local_path` uploads (see the trap note below). If you relocate the unit, keep `ReadWritePaths` pointing at the directory that holds `known_hosts` and your upload staging area.

### 4. Batch execution example

```
execute_batch {
  "command": "hostname && uptime",
  "timeout": 15,
  "max_parallel": 8,
  "hosts": [
    { "ip_address": "192.168.0.123" },
    { "ip_address": "10.0.0.5", "port": 2222, "username": "ops", "password": "***" },
    { "ip_address": "10.0.0.6", "password": "***" }
  ]
}
```

Returns a per-host status table (✅ exit=0 / ⚠️ exit≠0 / ❌ failure reason). Hosts without credentials fall back to the env defaults; a dead host is reported and skipped, never blocking the batch.

## Tools

| Tool | Purpose |
|---|---|
| `connect_default_host` | Verify the default host with whoami / hostname / uptime |
| `ping_host` | Cross-platform ping (Windows GBK output decoded to UTF-8) |
| `execute_command` | One-shot command over a pooled SSH connection, or `background=true` to detach and return a `task_id` (up to 2h) |
| `task_status` | Poll / incrementally read / stop a detached background task (`task_id="*"` lists tasks) |
| `execute_batch` | **Concurrent multi-host execution** of one command with per-host result aggregation |
| `quick_system_info` | Fast overview: kernel, uptime, root disk usage, memory |
| `network_info` | Interfaces with addresses, routes, DNS resolvers |
| `monitor_process` | Find processes by name substring with pid/owner/CPU/memory/uptime |
| `service_control` | systemctl start / stop / restart / status / enable / disable / reload / daemon-reload, plus `logs` (`journalctl -u`, `lines` 1–1000) |
| `create_interactive_session` | Open a persistent interactive SSH session (PTY) |
| `execute_interactive_command` | Run a command in the session; `cd`/`export` state survives across calls; auto-creates the session |
| `send_interactive_input` | Send input to an interactive command (password prompts, confirmations) |
| `get_real_time_output` | Read the session's latest output |
| `list_active_sessions` | List active sessions |
| `close_session` | Close a session |
| `file_operations` | read (`offset` / `max_bytes` ≤ 1 MiB / `encoding=base64`), write / create (`content`, `content_base64`, or streamed `local_path`; atomic replace with `mode` / `backup`), list, exists |

Credential overrides fall back to the environment defaults — they are **not** uniform across all 16 tools:

- `execute_command`, `service_control`, `file_operations` and the three monitoring tools (`quick_system_info`, `network_info`, `monitor_process`) accept `ip_address / username / password` plus `private_key / key_path / key_passphrase`; all of them **except the three monitoring tools** also accept `port`.
- `execute_batch` carries the same fields (`ip_address`, `port`, `username`, `password`, `private_key`, `key_path`, `key_passphrase`) per entry in `hosts`.
- `ping_host` runs a **local** ping (no SSH) and takes `host` / `count` only.
- The interactive-session tools (`send_interactive_input`, `get_real_time_output`, `list_active_sessions`, `close_session`) act on an already-open session and therefore take no credentials.

One-shot commands, `service_control`, `file_operations` and `execute_batch` share a credential-keyed **SSH connection pool** (2 min idle TTL, 64-connection cap, automatic reconnect on a dropped link); interactive PTY sessions and detached background tasks use dedicated connections. `execute_command`, `service_control` and `execute_batch` return **`structuredContent`** (`exit_code`, `stdout`, `stderr`, plus `results[]` for batches) alongside the existing text output.

> **Trap — `local_path` is server-side.** `local_path` is resolved on the filesystem of the machine running the MCP server, not on the SSH target. When the server runs as a hardened systemd unit (`PrivateTmp=true`, `ProtectSystem=strict`), the host `/tmp` is *not* visible to it: stage the source file under the unit's `WorkingDirectory` (or a `ReadWritePaths=` directory) or the upload fails with `no such file or directory`.

## Configuration

Environment variables provide the default connection; tool arguments override them per call.

| Variable | Required | Description |
|---|---|---|
| `HOST` / `LMT_HOST` | yes | Default target host (`LMT_` wins when both set) |
| `PORT` / `LMT_PORT` | no | Default SSH port, default 22 |
| `USERNAME` / `LMT_USERNAME` | yes | Default SSH user; prefer `LMT_USERNAME` on Windows (where `USERNAME` is an OS variable) |
| `PASSWORD` / `LMT_PASSWORD` | with keys | Default SSH password (optional when `PRIVATE_KEY`/`KEY_PATH` is set) |
| `PRIVATE_KEY` / `LMT_PRIVATE_KEY` | no | SSH private key PEM content |
| `KEY_PATH` / `LMT_KEY_PATH` | no | Path to an SSH private key file on the machine running this server |
| `KEY_PASSPHRASE` / `LMT_KEY_PASSPHRASE` | no | Passphrase for the private key, if encrypted |
| `LMT_HTTP_TOKEN` | HTTP mode | Bearer token for `/mcp`; mandatory for non-loopback binds |
| `LMT_KNOWN_HOSTS` | no | known_hosts path (default `~/.ssh/known_hosts`); changed keys always rejected |
| `LMT_STRICT_HOST_KEY` | no | `1`/`true` disables TOFU and requires pre-registered host keys |

At least one credential is required: password, private key, or both.

HTTP-mode variables (`LMT_HTTP_HOST`, `LMT_HTTP_PORT`, `LMT_HTTP_PATH`, `LMT_HTTP_TOKEN`) are listed together with their flags in the Streamable HTTP section above.

## Differences from the Python original

1. **File writes moved to SFTP**: the original's `echo '...' > path` quoting risks command injection / quote corruption; the Go version is binary-safe.
2. **Tighter prompt detection**: the original treats any output ending in `$ / # > ` as finished (command output ending in `> ` misfires); the Go version checks the last non-empty line plus a 400 ms idle window.
3. **Removed `get_mcp_config()`**: the original walked guessed MCP config file paths; env injection is the configuration.
4. Session keys changed from `ip` to `ip:port` (multiple ports per host coexist).
5. Added Streamable HTTP, `execute_batch`, per-tool credential overrides, and interactive-session auto-creation.
6. Shipped what the original README only advertised: `quick_system_info` / `network_info` / `monitor_process` tools and SSH private-key auth (the v1.0.16 code had neither).

## Known trade-offs

- Host keys are verified against `known_hosts` (`LMT_KNOWN_HOSTS`, default `~/.ssh/known_hosts`); unknown hosts follow TOFU and a changed key is always rejected. Set `LMT_STRICT_HOST_KEY=1` to refuse unknown hosts outright.
- Passwords travel in env/arguments as plaintext (common MCP config practice), same as the original.
- One-shot commands reuse pooled SSH connections (2 min idle TTL, 64-connection cap); a dead link is re-dialled once automatically, timeouts and non-zero exits are never retried.

## Documentation

- [Landing site](https://charlesqing.github.io/linux-mcp-toolkit/) — features, quick start, deployment guide.
- [Release runbook](RELEASE.zh-CN.md) — how to cut a release (tag push automation).
- [Changelog](CHANGELOG.md) — version history.

## License

MIT — see [LICENSE](LICENSE).
