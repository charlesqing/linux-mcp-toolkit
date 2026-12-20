# Changelog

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
