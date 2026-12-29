# gemini-mcp-hub 修复说明

本分支（`fix/security-harden`）基于上游 `shamisen-dev/gemini-mcp-hub` 的 `main`，修复了一批安全与稳定性问题，并补充了工具预设与危险命令确认等防护。

- 分支：`fix/security-harden`
- 提交：`55145c8` — `fix: harden admin API, tunnel and tool safety`
- 验证：`go build ./...`、`go vet ./...`、`go test ./...`、`node --check cf-worker/worker.js` 全部通过

## 安全修复

### 管理接口跨域防护

- 新增 `isAllowedAdminOrigin`（`internal/admin/admin.go`）：管理 API 对跨站浏览器请求返回 403。
  - 同源 `http(s)://` 请求（Host 严格相等）放行；
  - 内置扩展 `chrome-extension://` 放行；
  - 无 `Origin` 的 GET/HEAD（顶层导航、iframe 嵌入）放行——这些请求不改变状态，且响应不带 CORS 头，跨源不可读；
  - 无 `Origin` 的写请求若 `Sec-Fetch-Site` 为 `cross-site`，或 `Referer` 主机不匹配，拒绝；
  - 命令行工具等非浏览器客户端（无 Origin / Sec-Fetch-Site / Referer）照常可用。
- 删除通配 CORS：`/api/live/state`、`/api/live/tasks` 与项目扩展接口不再返回 `Access-Control-Allow-Origin: *`；扩展通过 `host_permissions` 访问，不依赖它。
- `/live` WebSocket 的 `CheckOrigin` 改用同一校验，修复原先前缀匹配 `http://127.0.0.1` 被 `http://127.0.0.1.evil.com` 绕过的问题。

### 隧道

- 管理端保存的隧道地址只接受 `https://`，拒绝 `http://`、`ws://` 以及带用户名密码的 URL。
- Worker 在隧道断开时只清理该连接上挂起的请求（`failPendingForSocket`），避免旧连接残留请求卡住。

### 信息暴露

- `/health` 只返回 `ok`、`service`、`name`、`version`、`runtime`、`uptimeSec`、`toolCount`；不再暴露 `readOnlyMode`、`disableShell`、`allowedRoots`、`adminPort` 及扩展字段。
- 敏感路径识别重写（`internal/security/security.go`）：
  - `.ssh`、`.aws`、`.gnupg`、`.kube`、`.azure` 按路径段精确匹配（原来按片段包含，目录本身能漏过，且容易误伤）；
  - 浏览器数据覆盖所有 profile 的 `Login Data`、`Login Data For Account`、`Cookies`、`Local State`、`Web Data`、`logins.json`、`key4.db`、`cookies.sqlite`，并补充 Linux 路径（Chrome / Edge / Brave / Firefox）；
  - 仍阻止 `.gemini/oauth_creds.json`、`.docker/config.json`。

### 自定义工具与工作区

- 自定义 HTTP 工具在只读模式下只允许 GET/HEAD；脚本类工具在只读模式下直接拒绝执行。
- 自定义脚本的工作目录必须通过白名单校验（`guard.ResolvePath`）且实际存在。
- 新配置的默认工作区从用户主目录收紧为 `<baseDir>/workspace`，并自动创建；`AllowedRoots` 只包含这个目录。已存在的 `config.json` 不受影响。
- 新配置默认关闭终端执行（`disableShell: true`）；已有配置里显式的 `disableShell: false` 保持不变。
- 浏览器调试端口不再写死 9222：从 `chromeDebugURL` 解析端口（无效回退 9222），`browser_control`、`sandbox_desktop`、管理端新标签统一使用。

### 危险命令二次确认

- `run_shell`、`terminal_session`、`run_script`、`manage_process(start)` 命中破坏性命令模式（递归删除、格式化磁盘、注册表/权限修改、下载管道执行、`Invoke-Expression`、关机、`taskkill /f`、`shutil.rmtree` 等）时，首次调用不执行并返回 `[needs_confirmation]`；必须由用户明确同意后带 `confirm: true` 重试（`internal/tools/exec_guard.go`）。

### 浏览器内网拦截

- `browser_control` 的 `navigate` / `new_tab` 默认阻止回环、私网、链路本地、CGNAT 及非 `http(s)` 协议（`file://`、`javascript:`、`chrome://` 等），重定向到内网地址同样拦截；新增配置 `browserBlockPrivate`（默认 `true`）与 `browserAllowedHosts` 白名单（`internal/tools/browser_guard.go`）。

### 工具预设

- 管理端新增一键工具预设（`POST /api/tools/preset`）：`writing`（仅读写文件/搜索/记忆 6 个工具）、`coding`（关闭桌面/浏览器/媒体预览工具）、`full`（全部启用）；自定义工具始终保留。

## 稳定性修复

### 资源占用

- 移除 24MB 内存硬限制、`SetGCPercent(25)` 和每 2 分钟一次的 `FreeOSMemory` / `TrimWorkingSet`（`cmd/mcp-hub/main.go`），避免频繁 GC 与卡顿。

### Cloudflare Worker / 隧道

- 修复 204、205、304 响应带流式 body 导致异常的问题。
- 请求体大于 128KB 时分块传输（`req` 标记 `chunked` → 多个 `req_body` → `req_end`），客户端拼装后转发；单请求体上限 64MB。
- 隧道发送失败时清理挂起请求，并通知客户端 `abort`。

### 进程与终端

- 被终止的 shell 任务 `exitCode` 记为 -1，不再显示 0。
- 终端会话命令超时后标记 `busy`，排空输出后才允许下一条命令，避免串输出；超时返回附带 `hint`，提示用 `close` 结束占用会话再重建。
- 超时参数 `timeoutSec <= 0` 时才重置为 300 秒；原来小于 5 秒也会被重置。
- `manage_process` 日志改为追加写入，不再截断旧日志。

### 文件工具

- `edit_file` 目标出现多次时默认报错并要求补充上下文；新增可选 `replace_all`（默认 `false`），设为 `true` 时替换全部匹配。
- `delete_file` 移入回收站失败时报错，不再回退为永久删除。
- `read_file` 到 `end_line` 即停止，不再继续遍历整个文件。

## 新增测试

- `internal/admin/admin_security_test.go`：Origin 校验表驱动测试、跨站策略修改被拒。
- `internal/config/config_test.go`：默认工作区位置、Chrome 调试端口解析、默认禁用终端且保留已有显式配置。
- `internal/mcp/health_test.go`：`/health` 不泄露配置。
- `internal/security/security_test.go`：敏感路径判断、路径解析。
- `internal/tools/files_test.go`：`edit_file` 的 `replace_all` 行为（默认拒绝多处匹配，开启后全部替换）。
- `internal/tools/browser_guard_test.go`：浏览器私网/协议拦截与白名单。
- `internal/tools/exec_guard_test.go`：危险命令确认与安全命令放行。

## 已知保留项

- MCP 端点本身仍保留 `Access-Control-Allow-Origin: *`：远程 MCP 客户端需要，且该路径由随机 `secretPath` 保护。


## v2.5.0 本地增强与修复（2026-12-23）
- **项目级规则注入**：`project_bootstrap` 新增 `readProjectRules(dir, 4096)`，支持 `.hubrules` / `CONTEXT.md`（拒绝符号链接、`utf8.DecodeLastRune` 安全截断、附带防 Prompt 注入声明，强化工具描述引导优先调用）。
- **长任务完成通知**：`internal/tray/tray_windows.go` 新增 `NIF_INFO` 气球通知，`exec.go` 仅在失败/超时或耗时 ≥15s 成功时弹窗降噪，`agents.go` 在任务完成/失败时弹窗。
- **一键撤销 `undo_last_edit`**：新增第 35 个原生 MCP 工具并加入「日常文件」预设白名单；支持 `preview_only`、`max_age_minutes`（解析失败拒绝）、空检查点友好提示。
- **配置包导出/导入与备份恢复**：新增 `/api/config/export`（支持 `?includeMemory=0`）、`/api/config/import`（严格校验 `preview`/`merge`/`replace`，读写 `projects.json`，导入前自动备份 `disabledTools` + `projects.json` + `memory/*.md`，写盘错误返回 HTTP 500）、`/api/config/restore-backup`。
- **控制台小白引导**：`internal/admin/ui.html` 新增首次启动 3 步引导向导卡片，新增「导出配置」「导入配置」「恢复备份」按钮。
- **测试与文档**：同步 `README.md` / `README_EN.md` 为 35 个工具，新增 `bundle_test.go` 与 `agentic_test.go`，`go test ./internal/admin/... ./internal/tools/... ./internal/mcp/...` 全部通过。
- **通知免打扰开关**：`config.Config` 新增 `DisableNotifications`（默认 `false`），在 `exec.go` / `agents.go` 弹窗前统一检查；已接入 `/api/status`、`/api/policy` 与 `ui.html` 的「通知免打扰」开关。
- **双向备份恢复**：`handleConfigRestoreBackup` 恢复前先保存 `pre-restore-*.json` 快照，选择备份时同时纳入 `pre-import-*` 和 `pre-restore-*` 并按修改时间取最新；`bundle_test.go` 已补充两次连续恢复来回切换的单元测试。
- **小白体验收尾**：`ui.html` 工具栏新增「新手引导」按钮可随时重开 3 步向导，向导第 3 步集成 `#obHealthBox` 一键体检卡片与「重新体检」按钮（检测可用工具数、公网接入点配置、终端权限与通知状态）。
- **最新构建产物**：`build-local\gemini-mcp-hub-new.exe`（`14,510,080` 字节，`2026/12/23 23:59:37`）。

## v2.6.0 安全加固与可观测性（2026-12-29）

- **项目级安全策略**：`config.Config` 新增 `projectPolicies`（`ProjectPolicy`：`preset` / `readOnly` / `disableShell` / `executionMode` / `disabledTools` / `allowedTools` / `safeCommands`），按当前工作区路径计算生效值（`EffectiveReadOnly`、`EffectiveDisableShell`、`EffectiveDisabledTools`、`EffectiveSafeCommands`、`EffectiveExecutionMode`）；管理端新增 `POST /api/projects/policy`，改完同步写回配置。
- **命令白名单与执行模式**：新增 `executionMode`（默认 `balanced`，可选 `turbo` / `confirm`，通过 MCP instructions 与工具列表后缀提示模型）、`allowWhitelistedShell`（默认 `true`）与 `safeCommandWhitelist`（默认 `DefaultSafeCommands()`）。`IsSafeWhitelistedCommand` 只放行严格匹配白名单前缀、且不含管道/重定向/子 shell 展开与危险参数的单一命令；只读模式下只放行 `git status` / `git diff` / `go version` 等观察型命令（`IsReadOnlySafeCommand`）；未命中白名单时按 `disableShell` / 只读策略拒绝执行。
- **审计时间线**：`internal/security` 新增 `AuditEvent`、`WithAuditContext`、`RecordAuditCall`、`ListAuditTimeline`，记录工具名、工作区、耗时、是否出错、脱敏后的错误摘要与截断后的参数摘要，保留最近 250 条并落盘 `audit-timeline.jsonl`（启动时加载尾部）；`internal/mcp/protocol.go` 在工具执行处接线；管理端新增 `GET /api/audit/timeline`，控制台新增审计时间线视图（可按「仅变更」过滤、按工具筛选）。
- **公网隧道熔断**：配置新增 `publicCircuitOpen` / `publicCircuitUntil`，管理端策略接口可一键开启/关闭；`internal/tunnel/tunnel.go` 的重连循环在熔断期内跳过出站连接并每 5 秒检查一次，到期自动恢复。
- **媒体自动压缩**：配置新增 `autoCompressMedia`（默认 `true`）与 `mediaCompressQuality`（默认 `82`）；`internal/media/inspect.go` 新增 `CompressImageBytes` / `CompressImageBase64`，在图片读取与预览路径（`files` / `browser` / `desktop` / `sandbox`）按配置自动压缩；PNG 压缩后尺寸不变时保持原图，GIF 保持原样。
- **选择器热更新**：管理端新增 `GET/POST /api/ext/selectors`（合并默认值后原子写回）；扩展 `content.js` 把选择器缓存到 `chrome.storage`，并随每 8 秒一次的 `loadProjects` 轮询重新拉取，`queryAllByKey` 对每个选择器单独容错并去重；`chrome-extension/` 与 `internal/admin/ext/` 两份副本保持一致。
- **检查更新**：配置新增 `updateRepo`（默认 `LOVE-Kumiko/gemini-mcp-hub`），管理端新增 `GET /api/update/check` 查询 GitHub Releases 最新版本并用 `compareSemver` 比较；控制台新增「检查更新」按钮，已是最新时显示当前版本。
- **版本号与文档**：`ServerVersion`、两份 `manifest.json` 统一为 **v2.6.0**；`README.md` / `README_EN.md` 增加 v2.6.0 新增说明并保留 v2.5.0 更新记录，体积文案改为与 release 产物一致的 `~9.4 MB`。
- **验证**：`go build ./...`、`go vet ./...`、`go test ./...`、`node --check`（扩展与 Worker）全部通过。
