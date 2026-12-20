# 发布流程说明（照着跑即可）

本仓库的发布完全由 GitHub Actions 自动完成：**推一个 `v*` 格式的 tag 就会自动跑测试、交叉编译、创建 Release 并上传产物**。
工作流文件：`.github/workflows/release.yml`，无需配置任何 Secret（使用内置 `GITHUB_TOKEN`，权限 `contents: write`）。

## 一、发布前检查（人工）

1. **确认代码就绪**：测试全部通过：
   ```bash
   go test ./...
   ```
2. **更新 CHANGELOG.md**：在顶部按现有格式加一段 `## [X.Y.Z] — 日期`。
3. **提交并推送主线**：
   ```bash
   git add -A && git commit -m "release: prepare vX.Y.Z" && git push origin main
   ```

> 注意：二进制内的版本号来自 **tag 名**（`github.ref_name`），通过 ldflags 注入
> `internal/version.PackageVersion`。所以**版本号只认 tag，不用改代码里的任何东西**。

## 二、打 tag 并触发发布（核心动作）

```bash
# 1. 打 tag（带注释的 tag，推荐）
git tag -a vX.Y.Z -m "Release vX.Y.Z"

# 2. 只推这个 tag —— 推送即触发发布
git push origin vX.Y.Z
```

## 三、工作流自动做什么

触发条件：`push` 到 `v*` tag。运行环境 `ubuntu-latest`，Go 1.25。

| 步骤 | 内容 |
|---|---|
| 1. Run tests | `go test -count=1 ./...`，**失败则整个发布中止** |
| 2. Cross-compile | `CGO_ENABLED=0` + `-trimpath -ldflags "-s -w -X ...PackageVersion=<tag>"`，产出 3 个包 |
| 3. Create Release | `softprops/action-gh-release@v2`，自动生成 Release Notes，上传产物 |

产出的 3 个产物（版本号取 tag，去掉 `v` 前缀），每个压缩包内含
顶层目录 `linux-mcp-toolkit-vX.Y.Z-<os>-<arch>/`（二进制 + `.env.example` + systemd 示例 unit）：

| 文件 | 平台 | 格式 |
|---|---|---|
| `linux-mcp-toolkit_X.Y.Z_linux-amd64.tar.gz` | Linux x86_64 | tar.gz |
| `linux-mcp-toolkit_X.Y.Z_linux-arm64.tar.gz` | Linux ARM64 | tar.gz |
| `linux-mcp-toolkit_X.Y.Z_windows-amd64.zip` | Windows x86_64 | zip |

## 四、发布后验证

1. 打开 https://github.com/charlesqing/linux-mcp-toolkit/actions 看 Release 工作流是否全绿。
2. Releases 页面确认：Release 挂在对应 tag、Notes 自动生成、3 个产物齐全（MB 量级）。
3. 下载产物抽查：`./linux-mcp-toolkit --version` 输出应等于 tag 名。

## 五、重发同一个版本（本次 v1.1.0 的做法）

tag 已存在但 Release 未发布时，删除旧 tag 重推即可触发：

```bash
git push origin :refs/tags/v1.1.0   # 删远端 tag
git tag -d v1.1.0                    # 删本地 tag
git tag -a v1.1.0 -m "Release v1.1.0"
git push origin v1.1.0               # 重新触发工作流
```

## 六、出问题怎么办

- 工作流红了：先看 Actions 日志里 `Run tests` 还是 `Cross-compile` 失败，本地复现后修掉再重发。
- 本机 HTTPS 推 GitHub 不稳时走本地代理（`HTTPS_PROXY=http://127.0.0.1:7897`）。
- tag 重推后 Release Notes 由 `generate_release_notes: true` 自动生成，无需手写。
