# Release notes body — read by `.github/workflows/release.yml` via `body_path`.
# Update this file BEFORE tagging a new version; the workflow publishes it verbatim.
# 中文说明见文末 / Chinese notes at the bottom.

## What's New in v1.3.0

A deployment-oriented release: everything below is reachable over a single Streamable HTTP endpoint, and the tool count is now **16**.

### Features

- **Binary uploads** — `file_operations` accepts `content_base64` or `local_path`. The server streams the file over SFTP straight to the target, so multi-megabyte artifacts never enter the LLM context. `read` gained `offset`, `max_bytes` and `encoding=base64`.
- **Atomic writes** — writes and uploads land in a same-directory temp file and are then `PosixRename`d over the target. `mode` (e.g. `0640`, `0755`) and `backup` (renames the previous file to `path.bak`) are supported, so an interrupted transfer no longer leaves a truncated binary or `.env`.
- **Detached long tasks** — `execute_command(background=true)` returns a `task_id` immediately (default 1800 s, max 7200 s). The new `task_status` tool streams incremental output or stops the task.
- **SSH connection pool** — one-shot commands, `service_control`, `file_operations` and `execute_batch` reuse pooled connections keyed by target plus credential fingerprint (2 min idle TTL, 64-connection cap). A dropped link is re-dialled once automatically; timeouts and non-zero exits are never retried.
- **Structured results** — `execute_command`, `service_control` and `execute_batch` now return `structuredContent` (`exit_code`, `stdout`, `stderr`, plus `results[]` for batches) next to the unchanged text output, so pipelines can consume JSON instead of scraping text.
- **`service_control` extras** — new `reload` and `daemon-reload` actions plus `logs` (`journalctl -u`, `lines` 1–1000).

### Bug fixes

- `journalctl --no-color` is rejected by systemd 252 (Rocky Linux 9). The `logs` action now uses the `SYSTEMD_COLORS=0` environment prefix, which is accepted everywhere and keeps ANSI codes out of the output.
- A peer-dropped connection surfaced as Windows' Winsock wording (`forcibly closed` / `wsarecv` / `wsasend`), which was missing from the reconnect allow-list, so the first call after a drop failed instead of reconnecting.

### Upgrade notes

- `file_operations` writes are atomic now; anything that relied on in-place truncation should re-read the file.
- `local_path` resolves on the filesystem of the **machine running the MCP server**, not on the SSH target. Under a hardened unit (`PrivateTmp=true`, `ProtectSystem=strict`) the host `/tmp` is invisible to the server — stage source files under the unit's `WorkingDirectory` or a `ReadWritePaths=` directory.

### Verification

- `go vet`, `go test -count=1 ./...` and cross-compilation for all five release targets pass.
- Release / CI / Pages workflows are green on this tag.
- Verified end-to-end against a live host over Streamable HTTP: 16 tools listed, `structuredContent` populated, a `background` task polled to `succeeded`, a 1 MiB random binary uploaded via `local_path` with a matching SHA-256, and `service_control logs` returning real journal output.

---

## 中文说明

### 新功能

- **二进制上传**：`file_operations` 支持 `content_base64` 与 `local_path`。服务端经 SFTP 直接流式传到目标机，多 MB 的产物不经过 LLM 上下文。`read` 新增 `offset`、`max_bytes`、`encoding=base64`。
- **原子写入**：写入与上传先落同目录临时文件，再 `PosixRename` 原子替换目标。支持 `mode`（如 `0640`、`0755`）与 `backup`（旧文件改名为 `path.bak`）；传输中断不再留下截断的二进制或 `.env`。
- **后台长任务**：`execute_command(background=true)` 立即返回 `task_id`（默认 1800 秒，上限 7200 秒）；新增 `task_status` 工具做增量输出轮询或停止任务。
- **SSH 连接池**：一次性命令、`service_control`、`file_operations`、`execute_batch` 复用按目标 + 凭据指纹隔离的连接（空闲 2 分钟回收、上限 64 条）。断链自动重拨一次；超时与非零退出不重试。
- **结构化返回**：`execute_command`、`service_control`、`execute_batch` 在原有文本之外附加 `structuredContent`（`exit_code`、`stdout`、`stderr`，批量另附 `results[]`），流水线无需再正则解析文本。
- **服务控制扩展**：`service_control` 新增 `reload`、`daemon-reload` 两个 action，以及 `logs`（`journalctl -u`，`lines` 1–1000）。

### 修复

- systemd 252（Rocky Linux 9）不识别 `journalctl --no-color`，`logs` 改用 `SYSTEMD_COLORS=0` 环境变量前缀，各版本通用且不残留 ANSI 颜色码。
- 被对端断开的连接在 Windows 上错误文案是 Winsock 的 `forcibly closed` / `wsarecv` / `wsasend`，原先不在重连白名单里，导致断链后首次调用直接失败而非自动重连。

### 升级提示

- `file_operations` 的写入现在是原子替换，依赖「原地截断写」的行为需要重新读取文件。
- `local_path` 在**运行 MCP 服务的那台机器**上解析，不是 SSH 目标机。在加固单元（`PrivateTmp=true`、`ProtectSystem=strict`）下，宿主机 `/tmp` 对服务不可见，源文件要放在单元的 `WorkingDirectory` 或 `ReadWritePaths=` 目录下。

### 验证

- `go vet`、`go test -count=1 ./...` 与五个平台交叉编译全部通过。
- Release / CI / Pages 三条流水线在该 tag 上全绿。
- 已在真实主机上通过 Streamable HTTP 端到端验证：16 个工具、结构化返回字段齐全、后台任务轮询到 `succeeded`、`local_path` 上传 1 MiB 随机二进制 SHA-256 一致、`service_control logs` 返回真实 journal 内容。

---

**Full Changelog**: https://github.com/charlesqing/linux-mcp-toolkit/compare/v1.2.1...v1.3.0
