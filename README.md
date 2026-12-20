# linux-mcp-toolkit (Go)

Linux 服务器管理 MCP 服务器（Go 版）。移植自 PyPI 包 `linux-mcp-toolkit` v1.0.16
（Python FastMCP + paramiko），Python 原版源码保留在 `legacy-python/` 作对照。

支持 **stdio**（本地 MCP 客户端）与 **Streamable HTTP**（共享守护进程，批量管理多主机）双传输。

## 功能（12 个工具）

| 工具 | 说明 |
|---|---|
| `connect_default_host` | 用环境变量里的默认主机跑 whoami/hostname/uptime 验证连通 |
| `ping_host` | 跨平台 ping（Windows GBK 输出自动解码为 UTF-8） |
| `execute_command` | 一次性执行命令，返回 exit code / stdout / stderr |
| `execute_batch` | **多主机并发批量执行**：主机列表并发跑同一命令，聚合成功/失败表格 |
| `service_control` | systemctl start/stop/restart/status/enable/disable 封装 |
| `create_interactive_session` | 建持久交互式 SSH 会话（PTY） |
| `execute_interactive_command` | 在会话内执行命令，cd/export 等状态跨调用保留；会话缺失时自动创建 |
| `send_interactive_input` | 向交互式命令发送输入（密码提示、确认等） |
| `get_real_time_output` | 读取会话最新输出 |
| `list_active_sessions` | 列出活跃会话 |
| `close_session` | 关闭会话 |
| `file_operations` | read/write/create（SFTP，二进制安全）/list/exists |

除 `ping_host` 外，所有 SSH 类工具均支持 `ip_address / port / username / password`
覆盖参数（**异构凭据**），缺省回落到环境变量——一个实例即可管理不同账密的多台主机。

## 双传输模式

### stdio（默认，WorkBuddy 本地）

MCP 客户端直连**二进制文件**（不限平台：Linux/macOS 用 Releases 里的 tar.gz，Windows 用 zip 的 exe）：

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "command": "/opt/linux-mcp/linux-mcp-toolkit",
      "env": { "HOST": "192.168.0.123", "PORT": "22", "USERNAME": "root", "PASSWORD": "..." }
    }
  }
}
```

> Release 产物覆盖 linux amd64/arm64、darwin amd64/arm64、windows amd64。

### Streamable HTTP（共享守护进程）

```bash
# 跳板机上启动（默认 127.0.0.1:9210/mcp；非 loopback 绑定必须带 token，拒绝裸奔）
linux-mcp-toolkit http --host 0.0.0.0 --port 9210 --token <secret> [--stateless]
```

MCP 客户端配置（与 openobserve / docmost 同构）：

```json
{
  "mcpServers": {
    "linux-mcp-toolkit": {
      "url": "http://<jump-host>:9210/mcp",
      "headers": { "Authorization": "Bearer <secret>" }
    }
  }
}
```

安全策略（参照 docmost-mcp-server）：
- **fail closed**：非 loopback 绑定且无 token → 拒绝启动
- Bearer token 常数时间比较（SHA-256 摘要，不泄漏长度）
- 无 token 的 loopback 绑定拒绝带 X-Forwarded-For 的代理请求
- `/healthz` 存活探针免鉴权；优雅关闭（SIGINT/SIGTERM，15s 宽限）

`--stateless`：无 Mcp-Session-Id 会话跟踪，每个请求独立，适合多客户端/无粘性负载均衡。

## 批量管理示例

```
execute_batch {
  "command": "hostname && uptime",
  "timeout": 15,
  "max_parallel": 8,
  "hosts": [
    {"ip_address": "192.168.0.123"},
    {"ip_address": "10.0.0.5", "port": 2222, "username": "ops", "password": "***"},
    {"ip_address": "10.0.0.6", "password": "***"}
  ]
}
```

返回逐台状态表（✅ exit=0 / ⚠️ exit≠0 / ❌ 失败原因），单台故障不影响其余主机。

## 构建

```
go build -ldflags "-s -w -X github.com/charlesqing/linux-mcp-toolkit/internal/version.PackageVersion=1.1.0" -o build/linux-mcp-toolkit.exe ./cmd/linux-mcp-toolkit
```

## 相对 Python 原版的改动

1. **文件写入改走 SFTP**：原版 `echo '...' > path` 拼接有命令注入/引号破坏风险，Go 版二进制安全。
2. **提示符检测收紧**：原版只看输出后缀 `$ / # > `（命令输出以 `> ` 结尾会误判），Go 版检查最后一个非空行 + 400ms 静默窗口。
3. **删除 `get_mcp_config()`**：原版遍历猜测 MCP 配置文件路径的冗余逻辑；env 注入即配置。
4. 会话键从 `ip` 变为 `ip:port`（同机多端口可共存）。
5. 新增 Streamable HTTP、`execute_batch`、全工具异构凭据、交互会话自动创建。

## 已知取舍

- Host key 校验沿用原版 `AutoAddPolicy` 语义（接受任意 key），仅适合内网工具场景。
- 密码走 env/参数明文（MCP 配置惯例），与原版一致。
- 一次性命令每调用新拨 SSH 连接；主机数 <50 无感，上千台再考虑连接池。
