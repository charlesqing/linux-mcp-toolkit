# Changelog

## [Unreleased]

### Documentation

- READMEs (English + 简体中文) 与实现逐项对齐：构建示例的版本号注入方式（发布流水线传的是
  **含 `v` 前缀的 tag 名**）、`http` 子命令的 flag / 环境变量对照表（补 `--token`、
  `LMT_HTTP_HOST` / `LMT_HTTP_PORT` / `LMT_HTTP_PATH`）、按工具区分的凭据覆盖说明
  （三个监控工具没有 `port`；`ping_host` 是本机 ping；交互会话类工具作用于已有会话、不接受凭据）。
- 部署章节补充 systemd 沙箱说明：`ProtectSystem=strict` 会把 `/opt/linux-mcp` 变成只读，
  缺少 `ReadWritePaths=` 时服务写不了 `known_hosts`，主机密钥只能钉在内存、每次重启重新 TOFU。

### Deployment

- `deploy/linux-mcp-toolkit.service` 增加 `ReadWritePaths=/opt/linux-mcp`，让 `known_hosts`
  与 `local_path` 暂存目录可写。
- `.env.example` 移除代码并不读取的 `LMT_HTTP_STATELESS`（stateless 目前只有 `--stateless` flag），
  并修正 `LMT_STRICT_HOST_KEY` 的示例值。

### Pages

- `docs/index.html` 补齐 v1.3.0 能力（二进制上传、原子写、后台长任务、SSH 连接池、
  结构化返回、`service_control logs`）、systemd 示例补 `ReadWritePaths`、导航增加中文 README 入口。

### Tests

- 新增文档一致性守卫 `internal/tools/docconsistency_test.go`：校验 README（中英）、
  `.env.example`、Pages 落地页里出现的**工具名 / 环境变量 / CLI flag** 都真实存在于代码中，
  且代码注册的工具与环境变量都有文档说明。纯名字比对，零误报。
  因为发布工作流在打 Release 前会跑 `go test -count=1 ./...`，文档漂移会**直接中止发版**。
  散文式断言（例如"所有工具都支持 port"）不在机器可校验范围内，仍需人工 review。

## [1.3.0] — 2027-01-02

Deployment-oriented improvements (16 tools):

- **Binary uploads**: `file_operations` adds `content_base64` and `local_path`
  (streamed from the MCP server's filesystem via SFTP, never entering the LLM
  context), plus `read` with `offset` / `max_bytes` / `encoding=base64`.
- **Atomic writes**: `sshx.WriteFileBytes` and `UploadLocalFile` write to a
  same-directory temp file, set `mode`, optionally back up to `.bak`, then
  `PosixRename` over the target. A dropped connection no longer leaves a
  truncated binary or `.env`.
- **Detached long tasks**: `execute_command(background=true)` returns a
  `task_id` immediately (default 1800s, max 7200s); new `task_status` tool
  polls incremental output or stops the task.
- **SSH connection pool**: one-shot commands, `service_control`,
  `file_operations` and `execute_batch` reuse pooled connections keyed by
  target + credential fingerprint (2 min idle TTL, 64-connection cap, retry
  once on a dead link including Windows Winsock `forcibly closed` errors).
- **`structuredContent`**: `execute_command`, `service_control` and
  `execute_batch` return `exit_code` / `stdout` / `stderr` (and `results[]`
  for batches) alongside the unchanged text output.
- **`service_control` actions**: adds `reload`, `daemon-reload` (no unit
  required) and `logs` (`journalctl -u` with `lines` 1–1000; uses
  `SYSTEMD_COLORS=0` for compatibility with systemd 252).
- Regression tests with an in-process SSH + SFTP server, including a 14 MiB
  binary upload verified by SHA-256 and pool reconnect tests.

## [1.2.1] — 2026-12-28

Security and reliability fixes from the v1.2.0 code review.

### Security

- **SSH host key verification** replaces `ssh.InsecureIgnoreHostKey()`: keys in
  `known_hosts` (`LMT_KNOWN_HOSTS`, default `~/.ssh/known_hosts`) are verified
  on every connection, a changed key is always rejected, and unknown hosts
  follow TOFU (disabled by `LMT_STRICT_HOST_KEY=1`).
- `service_control` validates the systemd unit name and shell-quotes it,
  closing a command-injection path.
- `ping_host` validates the target host against option injection and clamps
  echo count to 1–20; `execute_batch` caps host lists at 256.
- Streamable HTTP rejects cross-origin `Origin` headers that do not match
  `Host`.
- `send_interactive_input` no longer echoes `input_text` (often a password)
  in its response.
- Windows no longer inherits the OS `USERNAME` variable as an SSH default
  unless a default host is configured; `LMT_*` env aliases take precedence
  over legacy names everywhere.

### Fixed

- `ReadNewOutput` accumulated output across polling ticks instead of
  overwriting it each tick; its cursor stays in sync with `ExecuteCommand`.
- Interactive session output is bounded at 1 MiB and evicted on UTF-8 rune
  boundaries; truncated output no longer produces U+FFFD replacement chars.
- `service_control` and `file_operations` now enforce a default 30 s timeout
  (configurable via `timeout`), and command/ping timeouts are clamped.
- `execute_batch` uses a fixed worker pool instead of spawning one goroutine
  per host; IPv6 session keys and `host:port` parsing are handled with
  `net.SplitHostPort` / `net.JoinHostPort`.
- `sshx.Run` output accumulator is mutex-protected against concurrent
  stdout/stderr writes.

### Tests

- Added regression tests for host key verification, interactive buffer/cursor
  behavior, UTF-8 truncation, input validation, config precedence, HTTP
  origin checks and CLI flag parsing.

## [1.2.0] — 2026-12-20

### Added

- Three monitoring tools the original PyPI README advertised but the v1.0.16
  code never shipped: `quick_system_info` (kernel/uptime/disk/memory),
  `network_info` (interfaces/routes/resolvers) and `monitor_process`
  (ps + grep with pid/owner/CPU/memory/uptime).
- SSH private-key authentication, alongside password auth and combinable
  with it: `private_key` (inline PEM) / `key_path` (file) / `key_passphrase`
  per tool call, or `PRIVATE_KEY` / `KEY_PATH` / `KEY_PASSPHRASE` env.
  `execute_batch` host entries accept the same fields, so a fleet can mix
  password and key auth.
- Credential validation relaxed to "password or key" (was password-only).

## [1.1.0] — 2026-12-20

Go rewrite of the PyPI package `linux-mcp-toolkit` v1.0.16 (Python FastMCP +
paramiko). First Go release; Python source kept in `legacy-python/` for
reference.

### Added

- Dual transport: stdio (default) and Streamable HTTP (`http` subcommand) with
  Bearer auth (constant-time compare), fail-closed non-loopback binds,
  `/healthz` probe and graceful shutdown; `--stateless` mode supported.
- `execute_batch`: run one command on many hosts concurrently (default 8,
  cap 64) with per-host ✅/⚠️/❌ result aggregation.
- Heterogeneous credentials: every SSH tool accepts
  `ip_address/port/username/password` overrides falling back to env defaults.
- Interactive sessions auto-create on demand in
  `execute_interactive_command` (matches the original `get_session` behavior).
- Session keys are `ip:port`, so several ports on one host can coexist.
- Release automation: GitHub Actions workflow producing linux-amd64 /
  linux-arm64, darwin-amd64 / darwin-arm64 tarballs and a windows-amd64 zip
  per tag.

### Changed

- File writes go through SFTP instead of `echo '...' > path` (binary-safe,
  no shell-quoting/injection issues).
- Shell prompt detection checks the last non-empty line plus a 400 ms idle
  window, not just the raw output suffix.
- Windows `ping` output is decoded from GBK via a GB18030 fallback.

### Removed

- `get_mcp_config()` config-file scraping; env injection is the only config
  source, matching how MCP hosts work.
