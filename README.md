<p align="right">
  <strong>简体中文</strong> | <a href="./README_EN.md">English</a>
</p>

<div align="center">

<img src="./internal/admin/gemini-chan.png" width="108" height="108" alt="Gemini MCP Hub" />

# Gemini MCP Hub v2.6.0

**零依赖 Go 原生单文件 · 让网页版 / 桌面端 / 手机端 Gemini 拥有本机全能开发与零打扰 Computer Use 能力**

<p>
  仅 <strong>~9.4 MB</strong> 单文件 · 待机内存 <strong>&lt; 2 MB</strong> · 内置免费永久 Cloudflare Workers 隧道<br/>
  35 个原生与无限自定义 MCP 工具 · 7 套明亮动效主题 · Gemini 网页悬浮项目工作区 + 实时任务进度与交互选择卡
</p>

<p>
  <a href="./docs/SKILL-PROMPT.md">Gemini 技能指令模板</a> ·
  <a href="./cf-worker/worker.js">Cloudflare 永久隧道源码</a> ·
  <a href="https://github.com/LOVE-Kumiko/gemini-mcp-hub/releases">下载 v2.6.0 最新版</a>
</p>

</div>

---

# gemini-mcp-hub v2.6.0

本版本在 v2.5.0 的基础上完成了一轮安全加固与可观测性增强，并统一了版本号 **v2.6.0**。

## ✨ v2.6.0 新增

- **项目级安全策略**：按项目生效的工具预设与命令策略（命令白名单、二次确认、只读模式），设置页可查看当前生效值。
- **审计时间线**：控制台新增工具调用审计时间线，记录工具名、耗时、工作区与错误摘要，输出统一脱敏。
- **公网隧道熔断**：可一键开启公网熔断，断开当前隧道并阻止重连，到期自动恢复。
- **媒体自动压缩**：图片读取与预览按配置自动压缩，透明通道与动图保持原样。
- **选择器热更新**：Gemini 网页选择器在控制台编辑后约 8 秒内热生效，无需重载扩展。
- **检查更新**：控制台一键检查 GitHub Releases 新版本。

## 📦 v2.5.0 更新回顾

本版本重点围绕**项目级上下文复用、后台长任务提醒、一键安全撤销、无痛迁移备份与小白首启体验**进行升级，内置原生 MCP 工具数增至 **35 个**。

## ✨ 新增功能

- **项目级规则注入（`.hubrules` / `CONTEXT.md`）**
  - `project_bootstrap` 会自动读取项目根目录下的 `.hubrules` 或 `CONTEXT.md`（优先引导模型在任务开始时调用）。
  - 安全护栏：拒绝符号链接与目录，使用 `utf8.DecodeLastRune` 进行 UTF-8 安全 4KB 截断，并显式附加防 Prompt 注入声明（仅作上下文参考，优先级低于用户消息）。
- **长任务完成气球通知（`NIF_INFO`）与免打扰开关**
  - 在 Windows 托盘中接入原生 `NIF_INFO` 气球/Toast 通知：后台命令或 `dispatch_antigravity` 任务失败/超时时立即提醒，成功时仅在耗时 **≥ 15 秒** 后提醒以减少打扰。
  - 新增 `disableNotifications` 免打扰开关，已接入 `/api/status`、`/api/policy` 与控制台开关，开启后彻底静音。
- **极简一键撤销（`undo_last_edit`）**
  - 新增第 35 个原生 MCP 工具 **`undo_last_edit`**，并已加入「日常文件」预设白名单。
  - 支持 `preview_only` 预览与 `max_age_minutes`（默认 60 分钟，时间戳解析失败时拒绝自动撤销），空检查点时返回友好中文提示。
- **配置包导出 / 导入与双向备份恢复**
  - 新增 `/api/config/export`（支持 `?includeMemory=0` 选择是否包含本地记忆，不导出 `secretPath`、隧道 Token 或 API Key）。
  - 新增 `/api/config/import`：严格校验 `preview` / `merge` / `replace` 模式（非法 mode 返回 400），支持导出/导入 `projects.json`，并在导入前自动备份 `disabledTools`、`projects.json` 与 `memory/*.md` 至 `backups\pre-import-*.json`；写盘失败显式返回 HTTP 500。
  - 新增 `/api/config/restore-backup`：同时识别 `pre-import-*` 与 `pre-restore-*` 并按修改时间取最新；恢复前自动留存 `pre-restore-*.json` 快照，支持连续点击来回撤销。
- **控制台小白引导与一键体检**
  - 工具预设文案优化为更直觉的 **「日常文件 / 编程开发 / 全功能」**。
  - 工具栏新增 **「导出配置」「导入配置」「恢复备份」「新手引导」** 按钮与 **「通知免打扰」** 开关。
  - 新增**首次启动 3 步引导向导卡片**，第 3 步内置 **`#obHealthBox` 一键体检卡片**（检测可用工具数、公网接入点配置、终端权限与通知状态）与「重新体检」按钮。

## 🧪 测试与文档

- 同步更新 `README.md`、`README_EN.md`（工具总数 `34` → `35`，补全 `undo_last_edit` 说明）与 `FIXES.md`。
- 新增单元测试 `internal/admin/bundle_test.go`（导出、非法 mode 拦截、`merge` 写入与双向备份恢复）和 `internal/tools/agentic_test.go`（UTF-8 安全截断与 `undo_last_edit` 预览/恢复/空状态）。
- 全量测试 `go test ./...` 全部通过。

## ⬆️ 升级说明

1. 退出系统托盘中正在运行的旧版 `gemini-mcp-hub.exe`。
2. 备份旧程序与 `config.json` 后，替换为新版 `gemini-mcp-hub.exe`。
3. 重新启动后，点击控制台工具栏的 **「新手引导」** 或刷新 Gemini 页面即可生效。

> **安全与稳定性修复说明**：本仓库在 v2.0 基础上合入了安全与稳定性修复，当前版本 v2.6.0。完整说明见 [FIXES.md](./FIXES.md)。

### 修复摘要

- **安全**：管理接口与 `/live` 增加同源校验、去掉通配 CORS、隧道地址强制 `https://`、`/health` 信息收敛、敏感路径识别重写、自定义工具与只读模式约束、默认工作区收紧、默认关闭终端执行（`disableShell: true`）；`run_shell` / `run_script` / `terminal_session` / `manage_process` 命中破坏性命令时需 `confirm: true` 二次确认；`browser_control` 默认拦截回环/私网/链路本地地址（`browserBlockPrivate`，可用 `browserAllowedHosts` 加白）。
- **稳定性**：移除 24MB 内存硬限制与频繁 GC/`TrimWorkingSet`；修复 Worker 流式响应与分块请求；终端超时排空并附带 `close` 提示；`edit_file` 新增 `replace_all`（默认 `false`）；`delete_file` 回收站失败即报错；`read_file` 到 `end_line` 即停。
- **工具预设**：管理端新增「写作精简 / 代码开发 / 全功能」一键预设（`POST /api/tools/preset`），自定义工具始终保留。
- **测试**：新增 7 个测试文件；`go build ./...`、`go vet ./...`、`go test ./...`、`node --check cf-worker/worker.js` 全部通过。

## 界面预览

> 仅监听本机回环地址（单击任务栏托盘图标即开），内置 **7 套零黑紫明亮风格主题**（仲夏风铃 / 浮世晴川 / 白昼谐波 / 翡翠花窗 / 晴蓝漫画 / 弹珠汽水 / 碧海车站），并实时联动主控制台、后台画面与 Gemini 网页侧栏。

<p align="center">
  <img src="./docs/screenshots/dashboard-windchime.png" alt="Gemini MCP Hub 主舞台 - 仲夏风铃主题" width="100%" />
</p>

| 碧海车站主题 & 永久隧道直达状态 | Gemini 网页悬浮项目工作区 & 实时任务进度卡 |
| :---: | :---: |
| <img src="./docs/screenshots/dashboard-station.png" alt="Gemini MCP Hub - 碧海车站主题" width="100%" /> | <img src="./docs/screenshots/gemini-sidebar.png" alt="Gemini 网页版悬浮项目工作区与实时进度卡" width="100%" /> |

| 按项目分类的媒体产物画廊（支持批量回收站 / 双图对比） | 原生工具开关 & 自定义 MCP 工具工作室 |
| :---: | :---: |
| <img src="./docs/screenshots/media-gallery.png" alt="按项目分类的本地媒体产物画廊" width="100%" /> | <img src="./docs/screenshots/custom-tools.png" alt="本机原生工具开关与自定义 MCP 工具" width="100%" /> |

<p align="center">
  <img src="./docs/screenshots/sandbox-live.png" alt="后台隔离浏览器与触屏接管监视器" width="100%" />
</p>

---

## 核心特性

- **7 套明亮风格与专属物理动效系统**：彻底重构所有界面，提供「仲夏风铃 / 浮世晴川 / 白昼谐波 / 翡翠花窗 / 晴蓝漫画 / 弹珠汽水 / 碧海车站」7 套实时切换主题，附带主题专属过场幕布、顶部独立滑动指示条、60fps 低占用鼠标微交互画布与分主题删除退场动画。
- **Gemini 网页悬浮胶囊项目工作区（`chrome-extension/`）**：在 `gemini.google.com` 左侧自然悬浮，像 IDE 一样按本地项目文件夹归类历史对话；点 `+` 直接开启「任务」模式并自动归档；切换项目自动联动本地工作目录并可选**写入锁定**，防止 AI 误改其他项目文件。
- **Antigravity 同款实时进度与交互选择卡 + 极速模式**：内置 `update_progress`（右下角实时可折叠任务进度清单）与 `ask_user_choice`（可点击多选/单选决策卡片），支持 **极速（Turbo）/ 平衡 / 确认** 三档执行节奏与可选自动确认网页弹窗。
- **按项目分类的媒体产物画廊**：自动按已绑定项目归类图片/视频/音频，支持**批量多选删除（区分仅移出画廊 / 安全移入 Windows 回收站）**、一键清理失效文件、原生前置资源管理器高亮定位文件、全屏滚轮缩放灯箱、一键复制图片与双图滑动对比。
- **原生工具开关 & 自定义本机 MCP 工具**：35 个内置原生工具均可按需一键启用/停用；更可直接可视化创建 **PowerShell 脚本 / Windows CMD / 本机 HTTP 接口** 自定义 MCP 工具，支持参数 Schema 定义与在线试运行，保存即对 Gemini 生效。
- **零打扰后台 Computer Use & WebSocket 高清监视器（`/live`）**：内核级隐藏桌面 `WinSta0\GeminiSandbox` + 无头/沙盒隔离浏览器，绝不抢占前台键鼠；`/live` 支持 WebSocket 高清推流、触屏点击/滑动接管、多标签停靠与置顶画中画。

---

## 与传统方案对比

| 特性 | 传统脚本 / Node 桥接方案 | **Gemini MCP Hub (Go Native)** |
| :--- | :--- | :--- |
| **部署体积** | 60–150 MB（含运行时、`node_modules`、`cloudflared`） | **~9.4 MB 单文件 `.exe`，零外部依赖** |
| **常驻进程** | 2–3 个进程，占用 40–150 MB 内存 | **1 个原生进程，待机 < 2 MB / 活跃 ~6 MB** |
| **永久公网地址** | 临时隧道重启即失效，或需购买独立域名 | **内置 Cloudflare Workers Free + SQLite DO 永久固定 `*.workers.dev`** |
| **多项目与工作区隔离** | 对话混在一起，AI 容易写串目录 | **Gemini 网页悬浮项目工作区 + 活跃目录写入锁，切换项目即切工作区** |
| **自定义扩展能力** | 改代码重新编译才能加工具 | **控制台可视化新建 PowerShell / CMD / HTTP 工具 + 一键启停原生工具** |
| **零打扰 Computer Use** | 全局抢前台键鼠，直接打断用户工作/游戏 | **内核隐藏桌面 `WinSta0\GeminiSandbox` + 后台 UIA/`PrintWindow` + 沙盒浏览器，前台 0 干扰** |

---

## 架构总览

```mermaid
flowchart LR
  G["Gemini 网页 / 桌面 / 手机端<br/>+ 悬浮项目工作区扩展"] -- "HTTPS MCP (Streamable HTTP POST)" --> CF["Cloudflare Workers + SQLite Durable Object<br/>永久固定 *.workers.dev"]
  CF <-- "常驻 WSS 加密隧道 (15s 心跳 / 休眠秒连)" --> HUB["gemini-mcp-hub.exe (单进程 Go 原生)"]
  HUB --> T1["文件 / 搜索 / 回滚 & Git"]
  HUB --> T2["静默后台 Shell / 持久终端 / 自定义工具"]
  HUB --> T3["内核隔离桌面 / 后台 UIA / 媒体自检画廊"]
  HUB --> T4["无头 & 沙盒浏览器 CDP Set-of-Mark"]
  HUB --> UI["仅本机控制台<br/>7 套动效主题 + /live 实时画面 + 托盘"]
```

---

## 35 个内置原生工具一览（另支持无限自定义工具）

| 分类 | 工具列表 | 核心亮点 |
| :--- | :--- | :--- |
| **文件与代码 (10)** | `list_dir` `read_file` `batch_read` `code_outline` `write_file` `edit_file` `find_files` `grep_search` `fs_manage` `undo_last_edit` | 多核并发 `grep_search`；`read_file` 自动检视图片/视频；`.ps1` 自动补 UTF-8 BOM；并发零碰撞原子检查点与一键回滚；`undo_last_edit` 一键撤销上一步文件修改（支持 `preview_only` 预览与 `max_age_minutes` 安全窗口，默认 60 分钟） |
| **工作流交互与进度 (2)** | `update_progress` `ask_user_choice` | 在 Gemini 网页版与本机控制台同步弹出可折叠实时进度卡与可点击多选决策卡，支持自定义补充说明 |
| **媒体自检与一键预览 (1)** | `preview_media` | 本地图片高清视觉自检、视频多帧分镜 `visual_audit` 像素 + OCR 审计；自动归档至按项目分类的本地画廊并提供一键预览链接 |
| **连招与记忆 (4)** | `project_bootstrap` `run_pipeline` `edit_and_verify` `local_memory` | 1 步摸清项目；1 次往返本机零延迟连跑 10 步；改码后自动跑测试、失败自动回滚；跨对话持久记忆 |
| **Git (2)** | `git_inspect` `git_action` | 非交互式安全查看状态/Diff/日志，支持 `init -b`、一步 `checkout -b`、`branch -M`、提交与推送 |
| **终端与系统 (6)** | `run_shell` `job_status` `terminal_session` `run_script` `system_inspect` `manage_process` | 25s 自动转静默后台防云端超时；全链路 UTF-8；持久 PowerShell 会话；`manage_process` 支持端口过滤、`log_file` 与 `wait_port` |
| **零打扰后台桌面与隔离沙盒 (7)** | `sandbox_desktop` `window_control` `desktop_list_windows` `desktop_screenshot` `desktop_ocr_find` `desktop_input` `desktop_clipboard` | **`sandbox_desktop`** 在内核隐藏桌面 `WinSta0\GeminiSandbox` 独立运行 GUI 软件与真 GPU Chrome（0 前台打扰）；**`window_control`** 通过 UIA + `PrintWindow` 静默操作后台窗口；物理输入默认上锁防打扰 |
| **浏览器 Computer Use (1)** | `browser_control` | 默认 `mode="headless"` 静默无窗，支持 `mode="sandbox"` 隐藏桌面真 GPU Chrome；Set-of-Mark `[1][2][3]`、20 步连招、JS 报错与 `dom_audit`、2x Retina 视口模拟 |
| **派活与排障 (2)** | `dispatch_antigravity` `hub_logs` | 可选派发大型工程给本机 CLI 代理异步执行；随时查询带 `req_id` 与耗时的结构化运行日志 |

> 工具显示名（MCP `annotations.title`）已全部汉化为中文，Gemini 关联应用的工具权限列表会直接显示中文名。

---

## 极速上手（3 步零命令行，2 分钟完成）

> 全程**无需安装 Node.js / Go / Python**，无需手动编辑 `config.json`！

### 第 1 步：一键免费部署永久 Cloudflare 隧道
点击下方按钮登录免费 Cloudflare 账号（**无需购买域名**），填写自定义口令（`RELAY_ADMIN_TOKEN`）并部署：

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/LOVE-Kumiko/gemini-mcp-hub/tree/main/cf-worker" target="_blank">
    <img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare" />
  </a>
</p>

部署完成后记下你的永久网址（形如 `https://gemini-mcp-relay.<subdomain>.workers.dev`）和刚才填的口令。

### 第 2 步：下载程序，双击打开自动配置
1. 前往 [GitHub Releases](https://github.com/LOVE-Kumiko/gemini-mcp-hub/releases) 下载 `gemini-mcp-hub-windows-amd64.exe`，放到一个固定的文件夹。
2. **直接双击运行**——自动藏进右下角系统托盘并打开本机控制台：
   - 填入第 1 步的 Cloudflare 网址和口令，保存连接；
   - 在右上角 **「偏好与安全」** 打开 **「开机自动启动」** 并添加常用项目文件夹；
   - （可选）点 **「打开浏览器扩展目录」**，在 `edge://extensions` 或 `chrome://extensions` 开启开发者模式并加载该文件夹，即可在 Gemini 网页版获得悬浮项目工作区、实时进度卡与 `Alt+G` 后台画面侧边栏。

### 第 3 步：粘贴接入点进 Gemini
1. 在控制台主舞台点击 **「复制公网接入点」**。
2. 打开 **Gemini 网页版 / 桌面端 → 设置 → 关联应用（Connectors）→ `+ 自定义`**，粘贴地址保存（OAuth 两项留空），并把工具权限设为 **「允许」**。
3. 新建对话时切换到 **「任务」模式（Tasks）**（或在项目工作区直接点项目旁的 `+` 一键开启任务模式并自动归档），推荐配合 [docs/SKILL-PROMPT.md](./docs/SKILL-PROMPT.md) 中的技能指令使用。

<details>
<summary>开发者高级方式：命令行部署 Worker / 源码编译</summary>

#### 用 Wrangler CLI 部署 Cloudflare 隧道
```powershell
cd cf-worker
npx wrangler login
npx wrangler deploy
npx wrangler secret put RELAY_ADMIN_TOKEN
```

#### 从源码编译（需 Go 1.24+）
```powershell
go build -trimpath -ldflags="-s -w -H=windowsgui" -o gemini-mcp-hub.exe ./cmd/mcp-hub
```
</details>

---

## 安全设计

- **严格目录白名单 + 活跃项目写入锁**：默认拦截 `allowedRoots` 以外的路径、符号链接逃逸、UNC/设备前缀（`\\?\`）及 NTFS 备用数据流（`::$DATA`）；开启写入锁后 AI 仅能在当前活跃项目目录内新建与修改文件。
- **敏感目录硬拦截 + 输出脱敏**：硬编码禁止读写 `.ssh`、`.aws`、`.gnupg`、浏览器凭证数据库及自身 `config.json`；内置 Secret Shield 自动脱敏常见 API Key、Token 与私钥。
- **控制台严格回环隔离**：仅监听本机回环地址并校验 `Host`，绝不暴露到公网隧道；支持一键切换只读守护、禁用终端、逐项工具开关及密钥重置。

---

## 常用 CLI 命令

```powershell
.\gemini-mcp-hub.exe doctor   # 检查本机与 Cloudflare 远端连通性
.\gemini-mcp-hub.exe logs     # 查看最近 50 条运行日志
.\gemini-mcp-hub.exe version  # 查看版本号
```

## License

[MIT](./LICENSE)
