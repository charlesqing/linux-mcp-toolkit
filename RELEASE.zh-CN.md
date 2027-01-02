# 发布流程说明（照着跑即可）

本仓库的发布完全由 GitHub Actions 自动完成：**推一个 `v*` 格式的 tag 就会自动跑测试、交叉编译、创建 Release 并上传产物**。
工作流文件：`.github/workflows/release.yml`，无需配置任何 Secret（使用内置 `GITHUB_TOKEN`，权限 `contents: write`）。

## 一、发布前检查（人工）

1. **确认代码就绪**：测试全部通过：
   ```bash
   go vet ./... && go test -count=1 ./...
   ```
   其中 `internal/tools/docconsistency_test.go` 会校验 README（中英）、`.env.example`、
   Pages 落地页里的工具名 / 环境变量 / CLI flag 是否与代码一致——**文档漂移会让测试失败，
   进而中止发布**，所以新增工具或改环境变量时必须同步文档。
2. **更新 CHANGELOG.md**：在顶部按现有格式加一段 `## [X.Y.Z] — 日期`。
3. **更新 RELEASE_BODY.md**：把本次版本的「新增功能 / 修复了什么 / 升级提示 / 验证结论」
   写进这个文件（英文在前、中文在后，末尾保留 `**Full Changelog**` 链接）。
   发布工作流会用 `body_path: RELEASE_BODY.md` 把它的内容原样作为 Release 正文，
   所以**不改这个文件，Release 页面就看不到更新说明**。
4. **同步文档**：本次版本的新增/变更能力要同步到 `README.md`、`README.zh-CN.md`、
   `docs/index.html`（Pages 落地页）、`.env.example` 与 `deploy/linux-mcp-toolkit.service`，
   否则页面描述会与实际行为对不上。改 `docs/**` 会触发 Pages 重新部署。
5. **提交并推送主线**：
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
| 2. Cross-compile | `CGO_ENABLED=0` + `-trimpath -ldflags "-s -w -X ...PackageVersion=<tag>"`，产出 5 个包 |
| 3. Create Release | `softprops/action-gh-release@v2`，正文取自 `RELEASE_BODY.md`，上传产物 |

产出的 5 个产物（版本号取 tag 名，**含 `v` 前缀**，如 `v1.3.0`），每个压缩包内含
顶层目录 `linux-mcp-toolkit-vX.Y.Z-<os>-<arch>/`（二进制 + `.env.example` + systemd 示例 unit）：

| 文件 | 平台 | 格式 |
|---|---|---|
| `linux-mcp-toolkit-vX.Y.Z-linux-amd64.tar.gz` | Linux x86_64 | tar.gz |
| `linux-mcp-toolkit-vX.Y.Z-linux-arm64.tar.gz` | Linux ARM64 | tar.gz |
| `linux-mcp-toolkit-vX.Y.Z-darwin-amd64.tar.gz` | macOS Intel | tar.gz |
| `linux-mcp-toolkit-vX.Y.Z-darwin-arm64.tar.gz` | macOS Apple Silicon | tar.gz |
| `linux-mcp-toolkit-vX.Y.Z-windows-amd64.zip` | Windows x86_64 | zip |

## 四、发布后验证

1. 打开 https://github.com/charlesqing/linux-mcp-toolkit/actions 看 Release 工作流是否全绿。
2. Releases 页面确认：Release 挂在对应 tag、正文显示了本次「新增/修复/升级提示」、5 个产物齐全（MB 量级）。
3. 下载产物抽查：`./linux-mcp-toolkit --version` 输出应等于 tag 名。

### Release 正文为空/不对时的补救（不改工作流）

工作流已改用 `body_path: RELEASE_BODY.md`，正常情况下无需手工干预。若确实需要
直接改线上 Release 正文（补历史版本、改错字），用 REST API PATCH 即可：

```bash
TOKEN=$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill | sed -n 's/^password=//p')
curl -sS -X PATCH \
  -H "Authorization: Bearer $TOKEN" \
  -H "Accept: application/vnd.github+json" \
  -H "Content-Type: application/json" \
  https://api.github.com/repos/charlesqing/linux-mcp-toolkit/releases/<release_id> \
  -d @body.json
```

> 注意：本机 `hosts` 把 `api.github.com` 指到了错误 IP，且凭据令牌**没有 `workflow`
> scope**——改 `.github/workflows/*.yml` 必须走 **SSH remote** 推送（HTTPS + PAT 会被拒），
> 直连 api.github.com 要加 `--connect-to api.github.com:443:20.205.243.168:443`。

## 五、重发同一个版本（v1.1.0 就是这么做的）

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
- tag 重推后 Release 正文仍取自 `RELEASE_BODY.md`，**发版前一定要先改这个文件**；已发布的版本如需改写正文，用上面的 REST API PATCH。
