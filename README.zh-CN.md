# linux-mcp-toolkit (Go)

[![Docs](https://img.shields.io/badge/docs-GitHub_Pages-2ea043?logo=github&logoColor=white)](https://charlesqing.github.io/linux-mcp-toolkit/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/charlesqing/linux-mcp-toolkit)](https://github.com/charlesqing/linux-mcp-toolkit/releases)

[English](README.md) | 简体中文

一个用 Go 编写的 Linux 主机管理 [Model Context Protocol](https://modelcontextprotocol.io/) 服务器，基于 [mark3labs/mcp-go](https://github.com/mark3labs/mcp-go) 与 [x/crypto/ssh](https://pkg.go.dev/golang.org/x/crypto/ssh)。移植自 PyPI 包 `linux-mcp-toolkit` v1.0.16（Python FastMCP + paramiko），Python 原版源码保留在 [`legacy-python/`](legacy-python/) 作对照。

**单个静态二进制，零运行时依赖，一台主机或整个机群都能管。**

## 特性

- 16 个工具：一次性命令与**后台长任务**执行、systemd 服务控制、持久 PTY 交互会话、原子写入 SFTP 文件操作（含二进制流式上传）、跨平台 ping，**`execute_batch`** 多主机并发批量执行，外加原版 README 宣传了但从未实现的三个监控工具（`quick_system_info`、`network_info`、`monitor_process`）。
- **一个二进制，两种传输**：默认 stdio 运行；`http` 子命令启动带 Bearer 鉴权的 Streamable HTTP。
- **异构凭据**：会建立 SSH 连接的工具均支持 `ip_address / username / password` 覆盖参数（多数还支持 `port`）并回落到环境变量默认值——一个实例即可管理不同账密的多台主机。**密码与私钥认证都支持**（每次调用可传 `private_key` / `key_path` / `key_passphrase`，或用 `PRIVATE_KEY` / `KEY_PATH` / `KEY_PASSPHRASE` 环境变量），且可组合使用。
- **批量执行**：`execute_batch` 对主机列表并发（默认 8 并发，上限 64）执行同一命令，聚合逐台 ✅/⚠️/❌ 状态表；单台故障不影响其余主机。
- **连接池与结构化返回**：一次性命令复用按凭据隔离的 SSH 连接（空闲 2 分钟回收、上限 64 条、断链自动重连）；`execute_command`、`service_control`、`execute_batch` 在文本之外返回机器可读的 `structuredContent`（`exit_code`、`stdout`、`stderr`、`results[]`）。
- 安全 HTTP 守护进程：fail-closed 鉴权（非 loopback 绑定无 token 拒绝启动）、token 常数时间比较、`/healthz` 探针、优雅关闭。
- 会话按 `ip:port` 键控（同机多端口可共存）；交互会话首次使用时自动创建。

## 快速开始

**预编译二进制发布在 [Releases 页面](https://github.com/charlesqing/linux-mcp-toolkit/releases/latest)**：Linux（amd64/arm64）、macOS（amd64/arm64）、Windows（amd64）——下载、`chmod +x`、直接运行；每个压缩包内含 `.env.example` 与 systemd unit 示例。

或从源码构建：

```bash
git clone https://github.com/charlesqing/linux-mcp-toolkit.git
cd linux-mcp-toolkit

go build -trimpath \
  -ldflags "-s -w -X github.com/charlesqing/linux-mcp-toolkit/internal/version.PackageVersion=v1.3.0" \
  -o dist/linux-mcp-toolkit ./cmd/linux-mcp-toolkit
./dist/linux-mcp-toolkit --version   # linux-mcp-toolkit v1.3.0
```

版本号在编译期注入。发布流水线把 **tag 名**（`v1.3.0`）原样传进去，所以 `--version` 永远与下载到的 tag 一致——自己构建时保留 `v` 前缀即可得到同样的输出。

## 部署

同一个二进制支持两种传输，按客户端类型二选一：

- **stdio**：MCP 客户端直接拉起二进制。适合本地客户端（WorkBuddy、Claude Desktop、Cursor、Cline 等），无网络暴露。
- **Streamable HTTP**：二进制作为 HTTP 服务跑在跳板机上，客户端连 `http://host:port/mcp`。适合共享/远程部署与机群管理——SSH 由服务统一发起。

### 1. stdio 模式（本地 MCP 客户端）

MCP 客户端直连**二进制文件**（不限平台：Linux/macOS/Windows，配置里不强制 `.exe` 后缀）：

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "command": "/opt/linux-mcp/linux-mcp-toolkit",
      "env": {
        "HOST": "192.168.0.123",
        "PORT": "22",
        "USERNAME": "root",
        "PASSWORD": "替换为你的密码"
      }
    }
  }
}
```

参数优先级与 Python 原版一致：显式工具参数 > 环境变量 > 默认值。

### 2. Streamable HTTP 模式（共享守护进程 / 机群管理）

用 `http` 子命令启动：

```bash
HOST=192.168.0.123 USERNAME=root PASSWORD=... \
LMT_HTTP_TOKEN=$(openssl rand -hex 32) \
  linux-mcp-toolkit http --host 0.0.0.0 --port 9210 --stateless
```

在任何支持 Streamable HTTP 的客户端里配置 URL 与鉴权头：

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "url": "http://<跳板机>:9210/mcp",
      "headers": { "Authorization": "Bearer <LMT_HTTP_TOKEN>" }
    }
  }
}
```

常用 flag 与变量：`--host`（默认 `127.0.0.1`）、`--port`（默认 `9210`）、`--path`（默认 `/mcp`）、`--token`、`--stateless`；`--help` 打印同样的说明，`--version` 打印编译期版本号。

| Flag | 环境变量回退 | 默认值 |
|---|---|---|
| `--host` | `LMT_HTTP_HOST` | `127.0.0.1` |
| `--port` | `LMT_HTTP_PORT` | `9210` |
| `--path` | `LMT_HTTP_PATH` | `/mcp` |
| `--token` | `LMT_HTTP_TOKEN` | ——（非 loopback 绑定必填） |
| `--stateless` | ——（仅 flag） | `false` |

端点：`POST /mcp`、`GET /healthz`。

安全策略（参照 [docmost-mcp-server](https://github.com/charlesqing/docmost-mcp-server)）：

- **fail closed**：非 loopback 绑定且无 token → 拒绝启动。
- Bearer token 常数时间比较（SHA-256 摘要，不泄漏长度）。
- 校验 `Origin`：与 `Host` 不一致的跨源请求直接拒绝（403），防浏览器 DNS rebinding / 跨源调用。
- 无 token 的 loopback 绑定拒绝带 `X-Forwarded-For` 的代理请求。
- **SSH 主机密钥校验**：`known_hosts` 中的密钥每次连接都会比对，密钥变更一律拒绝；未知主机默认 TOFU 首次信任，可用 `LMT_STRICT_HOST_KEY=1` 关闭。
- `/healthz` 探针免鉴权；优雅关闭（SIGINT/SIGTERM，15s 宽限）。
- `--stateless`：不跟踪 `Mcp-Session-Id`，每个请求独立——适合多客户端与无粘性负载均衡。

### 3. Linux 服务器（systemd）

随包附带的 `deploy/linux-mcp-toolkit.service` unit 以非 root 用户 + 加固项（`NoNewPrivileges`、`ProtectSystem=strict`、`PrivateTmp`）运行 HTTP 守护进程。凭据与 `LMT_HTTP_TOKEN` 放在 `chmod 600` 的 `EnvironmentFile` 里——不要写在 unit 的 `Environment=` 中（任何本地用户可经 `systemctl cat` 读到）。

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now linux-mcp-toolkit
curl -s http://127.0.0.1:9210/healthz
```

> **沙箱 —— `ProtectSystem=strict` 会把 `/opt/linux-mcp` 变成只读。** 因此随包 unit 额外加了 `ReadWritePaths=/opt/linux-mcp`：没有它，服务写不了 `known_hosts`，新学到的主机密钥只能**钉在内存里**，每次重启都会重新 TOFU 一次——此时主机密钥被更换也会被静默接受。同一目录也是 `local_path` 上传的暂存位置（见下方陷阱提示）。如果把 unit 挪到别的路径，记得让 `ReadWritePaths` 指向存放 `known_hosts` 与暂存文件的目录。

### 4. 批量管理示例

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

返回逐台状态表（✅ exit=0 / ⚠️ exit≠0 / ❌ 失败原因）。未带凭据的主机回落到环境变量默认值；坏主机只记录并跳过，绝不阻塞整批。

## 工具列表

| 工具 | 说明 |
|---|---|
| `connect_default_host` | 用环境变量里的默认主机跑 whoami / hostname / uptime 验证连通 |
| `ping_host` | 跨平台 ping（Windows GBK 输出自动解码为 UTF-8） |
| `execute_command` | 一次性执行命令，返回 exit code / stdout / stderr；`background=true` 可脱离请求后台运行（最长 2 小时）并返回 `task_id` |
| `task_status` | 轮询 / 增量读取 / 停止后台任务（`task_id="*"` 列出全部） |
| `execute_batch` | **多主机并发批量执行**：同一命令跑主机列表，逐台聚合结果 |
| `quick_system_info` | 快速系统概览：内核、uptime、根分区用量、内存 |
| `network_info` | 网卡与地址、路由表、DNS 解析器 |
| `monitor_process` | 按名称子串找进程，显示 pid/属主/CPU/内存/运行时长 |
| `service_control` | systemctl start / stop / restart / status / enable / disable / reload / daemon-reload，以及 `logs`（`journalctl -u`，`lines` 1–1000） |
| `create_interactive_session` | 建持久交互式 SSH 会话（PTY） |
| `execute_interactive_command` | 在会话内执行命令，cd/export 等状态跨调用保留；会话缺失时自动创建 |
| `send_interactive_input` | 向交互式命令发送输入（密码提示、确认等） |
| `get_real_time_output` | 读取会话最新输出 |
| `list_active_sessions` | 列出活跃会话 |
| `close_session` | 关闭会话 |
| `file_operations` | read（`offset` / `max_bytes` ≤ 1 MiB / `encoding=base64`）；write / create（`content`、`content_base64` 或服务端 `local_path` 流式上传，原子替换 + `mode` / `backup`）；list / exists |

凭据覆盖参数回落到环境变量默认值，但**并非 16 个工具完全一致**：

- `execute_command`、`service_control`、`file_operations` 与三个监控工具（`quick_system_info`、`network_info`、`monitor_process`）支持 `ip_address / username / password`，外加 `private_key / key_path / key_passphrase`；其中**除三个监控工具外**都支持 `port`。
- `execute_batch` 在 `hosts` 的每一项里携带同样的字段（`ip_address`、`port`、`username`、`password`、`private_key`、`key_path`、`key_passphrase`）。
- `ping_host` 是**本机** ping（不走 SSH），只接受 `host` / `count`。
- 交互会话类工具（`send_interactive_input`、`get_real_time_output`、`list_active_sessions`、`close_session`）作用于已打开的会话，因此不接受凭据。

一次性命令、`service_control`、`file_operations` 与 `execute_batch` 共享按凭据隔离的 **SSH 连接池**（空闲 2 分钟回收、上限 64 条、断链自动重连）；交互式 PTY 会话与后台长任务使用独立连接。`execute_command`、`service_control` 与 `execute_batch` 在原有文本之外同步返回 **`structuredContent`**（`exit_code`、`stdout`、`stderr`，批量另附 `results[]`）。

> **陷阱 —— `local_path` 是「服务端路径」。** `local_path` 在**运行 MCP 服务的那台机器**上解析，而不是 SSH 目标机。当服务以加固的 systemd 单元运行（`PrivateTmp=true`、`ProtectSystem=strict`）时，宿主机的 `/tmp` 对它**不可见**：源文件要放到单元的 `WorkingDirectory`（或 `ReadWritePaths=` 指定的目录）下，否则会报 `no such file or directory`。

## 配置

环境变量提供默认连接参数，工具参数按调用覆盖。

| 变量 | 必填 | 说明 |
|---|---|---|
| `HOST` / `LMT_HOST` | 是 | 默认目标主机（`LMT_` 优先） |
| `PORT` / `LMT_PORT` | 否 | 默认 SSH 端口，默认 22 |
| `USERNAME` / `LMT_USERNAME` | 是 | 默认 SSH 用户；Windows 上建议用 `LMT_USERNAME`（`USERNAME` 是系统变量） |
| `PASSWORD` / `LMT_PASSWORD` | 有密钥时 | 默认 SSH 密码（设置了 `PRIVATE_KEY`/`KEY_PATH` 时可不填） |
| `PRIVATE_KEY` / `LMT_PRIVATE_KEY` | 否 | SSH 私钥 PEM 内容 |
| `KEY_PATH` / `LMT_KEY_PATH` | 否 | SSH 私钥文件路径（本机路径） |
| `KEY_PASSPHRASE` / `LMT_KEY_PASSPHRASE` | 否 | 私钥口令（加密密钥时） |
| `LMT_HTTP_TOKEN` | HTTP 模式 | `/mcp` 的 Bearer token；非 loopback 绑定必填 |
| `LMT_KNOWN_HOSTS` | 否 | known_hosts 路径（默认 `~/.ssh/known_hosts`）；密钥变更一律拒绝 |
| `LMT_STRICT_HOST_KEY` | 否 | `1`/`true` 关闭 TOFU，要求所有主机预先登记密钥 |

至少需要一种凭据：密码、私钥，或两者都配。

HTTP 模式的环境变量（`LMT_HTTP_HOST`、`LMT_HTTP_PORT`、`LMT_HTTP_PATH`、`LMT_HTTP_TOKEN`）已在上方 Streamable HTTP 一节的表格中与对应 flag 一并列出。

## 相对 Python 原版的改动

1. **文件写入改走 SFTP**：原版 `echo '...' > path` 拼接有命令注入/引号破坏风险，Go 版二进制安全。
2. **提示符检测收紧**：原版只看输出后缀 `$ / # > `（命令输出以 `> ` 结尾会误判），Go 版检查最后一个非空行 + 400ms 静默窗口。
3. **删除 `get_mcp_config()`**：原版遍历猜测 MCP 配置文件路径的冗余逻辑；env 注入即配置。
4. 会话键从 `ip` 变为 `ip:port`（同机多端口可共存）。
5. 新增 Streamable HTTP、`execute_batch`、全工具异构凭据、交互会话自动创建。
6. 把原版 README 只写在宣传里、代码里没有的东西做成了真功能：`quick_system_info` / `network_info` / `monitor_process` 工具与 SSH 私钥认证（v1.0.16 代码里两者皆无）。

## 已知取舍

- 主机密钥按 `known_hosts`（`LMT_KNOWN_HOSTS`，默认 `~/.ssh/known_hosts`）校验；未知主机走 TOFU，密钥变更一律拒绝；设 `LMT_STRICT_HOST_KEY=1` 则直接拒绝未知主机。
- 密码走 env/参数明文（MCP 配置惯例），与原版一致。
- 一次性命令复用 SSH 连接池（空闲 2 分钟回收、上限 64 条）；断链自动重拨一次，超时与非零退出不重试。

## 文档

- [落地页](https://charlesqing.github.io/linux-mcp-toolkit/) — 特性、快速开始、部署指南。
- [发布手册](RELEASE.zh-CN.md) — tag 推送自动发版流程。
- [变更记录](CHANGELOG.md) — 版本历史。

## 许可

MIT — 见 [LICENSE](LICENSE)。
