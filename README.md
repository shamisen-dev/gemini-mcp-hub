<p align="right">
  <strong>简体中文</strong> | <a href="./README_EN.md">English</a>
</p>

<div align="center">

<img src="./internal/admin/gemini-chan.png" width="108" height="108" alt="Gemini MCP Hub" />

# Gemini MCP Hub v2.4

<p>
  <a href="https://github.com/shamisen-dev/gemini-mcp-hub/releases"><img src="https://img.shields.io/github/v/release/shamisen-dev/gemini-mcp-hub?style=flat-square&color=16a34a" alt="Release" /></a>
  <a href="https://github.com/shamisen-dev/gemini-mcp-hub/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/shamisen-dev/gemini-mcp-hub/ci.yml?branch=main&style=flat-square&label=CI" alt="CI" /></a>
  <img src="https://img.shields.io/badge/Go-1.24-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.24" />
  <img src="https://img.shields.io/badge/Platform-Windows-0078D6?style=flat-square" alt="Windows" />
  <a href="./LICENSE"><img src="https://img.shields.io/github/license/shamisen-dev/gemini-mcp-hub?style=flat-square" alt="MIT License" /></a>
</p>

**零依赖 Go 原生单文件 · 让网页版 / 桌面端 / 手机端 Gemini 拥有本机全能开发与零打扰 Computer Use 能力**

<p>
  仅 <strong>~10 MB</strong> 单文件 · 待机内存 <strong>&lt; 2 MB</strong> · 内置免费永久 Cloudflare Workers 隧道<br/>
  35+ 原生与自定义 MCP 工具 · 7 套明亮动效主题 · Gemini 网页悬浮项目工作区 + 实时任务进度与交互选择卡
</p>

<p>
  <a href="./docs/SKILL-PROMPT.md">Gemini 技能指令模板</a> ·
  <a href="./cf-worker/worker.js">Cloudflare 永久隧道源码</a> ·
  <a href="https://github.com/shamisen-dev/gemini-mcp-hub/releases">下载 v2.4 最新版</a>
</p>

</div>

---

## v2.0 界面与核心升级预览

> 仅监听本机回环地址 `http://127.0.0.1:28791`（单击任务栏托盘图标即开），内置 **7 套零黑紫明亮风格主题**（仲夏风铃 / 浮世晴川 / 白昼谐波 / 翡翠花窗 / 晴蓝漫画 / 弹珠汽水 / 碧海车站），并实时联动主控制台、后台画面与 Gemini 网页侧栏。

<p align="center">
  <img src="./docs/screenshots/dashboard-windchime.png" alt="Gemini MCP Hub v2.0 主舞台 - 仲夏风铃主题" width="100%" />
</p>

| 碧海车站主题 & 永久隧道直达状态 | Gemini 网页悬浮项目工作区 & 实时任务进度卡 |
| :---: | :---: |
| <img src="./docs/screenshots/dashboard-station.png" alt="Gemini MCP Hub v2.0 - 碧海车站主题" width="100%" /> | <img src="./docs/screenshots/gemini-sidebar.png" alt="Gemini 网页版悬浮项目工作区与实时进度卡" width="100%" /> |

| 按项目分类的媒体产物画廊（支持批量回收站 / 双图对比） | 原生工具开关 & 自定义 MCP 工具工作室 |
| :---: | :---: |
| <img src="./docs/screenshots/media-gallery.png" alt="按项目分类的本地媒体产物画廊" width="100%" /> | <img src="./docs/screenshots/custom-tools.png" alt="本机原生工具开关与自定义 MCP 工具" width="100%" /> |

<p align="center">
  <img src="./docs/screenshots/sandbox-live.png" alt="后台隔离浏览器与触屏接管监视器" width="100%" />
</p>

---

## v2.0 有哪些重磅进化？

- **7 套明亮风格与专属物理动效系统**：彻底重构所有界面，提供「仲夏风铃 / 浮世晴川 / 白昼谐波 / 翡翠花窗 / 晴蓝漫画 / 弹珠汽水 / 碧海车站」7 套实时切换主题，附带主题专属过场幕布、顶部独立滑动指示条、60fps 低占用鼠标微交互画布与分主题删除退场动画。
- **Gemini 网页悬浮胶囊项目工作区（`chrome-extension/`）**：在 `gemini.google.com` 左侧自然悬浮，像 IDE 一样按本地项目文件夹归类历史对话；点 `+` 直接开启「任务」模式并自动归档；切换项目自动联动本地工作目录并可选**写入锁定**，防止 AI 误改其他项目文件。
- **Antigravity 同款实时进度与交互选择卡 + 极速模式**：内置 `update_progress`（右下角实时可折叠任务进度清单）与 `ask_user_choice`（可点击多选/单选决策卡片），支持 **极速（Turbo）/ 平衡 / 确认** 三档执行节奏与可选自动确认网页弹窗。
- **按项目分类的媒体产物画廊**：自动按已绑定项目归类图片/视频/音频，支持**批量多选删除（区分仅移出画廊 / 安全移入 Windows 回收站）**、一键清理失效文件、原生前置资源管理器高亮定位文件、全屏滚轮缩放灯箱、一键复制图片与双图滑动对比。
- **原生工具开关、本地技能中心 & 自定义 MCP 工具**：35 个内置原生工具均可按需一键启用/停用；自动扫描 `~/.gemini/skills`、`~/.agents/skills`、项目 `.agents/skills` 及自定义目录中的 `SKILL.md`，内置 `docs/SKILL-PROMPT.md` 模板并通过 `skill_library` 工具与 MCP `resources/list` / `resources/read` 暴露给 Gemini，控制台支持预览、启停开关、刷新与一键复制；更可直接可视化创建 **PowerShell / CMD / HTTP** 自定义 MCP 工具。
- **零打扰后台 Computer Use & WebSocket 高清监视器（`/live`）**：内核级隐藏桌面 `WinSta0\GeminiSandbox` + 无头/沙盒隔离浏览器，绝不抢占前台键鼠；`/live` 支持 WebSocket 高清推流、触屏点击/滑动接管、多标签停靠与置顶画中画。

---

## 与传统方案对比

| 特性 | 传统脚本 / Node 桥接方案 | **Gemini MCP Hub v2.0 (Go Native)** |
| :--- | :--- | :--- |
| **部署体积** | 60–150 MB（含运行时、`node_modules`、`cloudflared`） | **~9.7 MB 单文件 `.exe`，零外部依赖** |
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
  CF <-- "常驻 WSS 加密隧道 (15s 心跳 / 休眠秒连)" --> HUB["gemini-mcp-hub.exe (单进程 Go 原生)<br/>127.0.0.1:28790"]
  HUB --> T1["文件 / 搜索 / 回滚 & Git"]
  HUB --> T2["静默后台 Shell / 持久终端 / 自定义工具"]
  HUB --> T3["内核隔离桌面 / 后台 UIA / 媒体自检画廊"]
  HUB --> T4["无头 & 沙盒浏览器 CDP Set-of-Mark"]
  HUB --> UI["仅本机控制台 127.0.0.1:28791<br/>7 套动效主题 + /live 实时画面 + 托盘"]
```

---

## 35 个内置原生工具一览（另支持无限自定义工具）

| 分类 | 工具列表 | 核心亮点 |
| :--- | :--- | :--- |
| **文件与代码 (9)** | `list_dir` `read_file` `batch_read` `code_outline` `write_file` `edit_file` `find_files` `grep_search` `fs_manage` | 零分配多核并发 `grep_search`；`read_file` 自动检视图片/视频；`.ps1` 自动补 UTF-8 BOM；并发零碰撞原子检查点与一键回滚 |
| **工作流交互与进度 (2)** | `update_progress` `ask_user_choice` | 在 Gemini 网页版与本机控制台同步弹出可折叠实时进度卡与可点击多选决策卡，支持自定义补充说明 |
| **媒体自检与一键预览 (1)** | `preview_media` | 本地图片高清视觉自检、视频多帧分镜 `visual_audit` 像素 + OCR 审计；自动归档至按项目分类的本地画廊并提供一键预览链接 |
| **连招、记忆与撤销 (5)** | `project_bootstrap` `run_pipeline` `edit_and_verify` `local_memory` `undo_last_edit` | 1 步摸清项目；1 次往返本机零延迟连跑 10 步；改码后自动跑测试、失败自动回滚；跨对话持久记忆；`undo_last_edit` 支持预览与一键撤销上一步修改 |
| **Git (2)** | `git_inspect` `git_action` | 非交互式安全查看状态/Diff/日志，支持 `init -b`、一步 `checkout -b`、`branch -M`、提交与推送 |
| **终端与系统 (6)** | `run_shell` `job_status` `terminal_session` `run_script` `system_inspect` `manage_process` | 25s 自动转静默后台防云端超时；全链路 UTF-8；持久 PowerShell 会话；`manage_process` 支持端口过滤、`log_file` 与 `wait_port` |
| **零打扰后台桌面与隔离沙盒 (7)** | `sandbox_desktop` `window_control` `desktop_list_windows` `desktop_screenshot` `desktop_ocr_find` `desktop_input` `desktop_clipboard` | **`sandbox_desktop`** 在内核隐藏桌面 `WinSta0\GeminiSandbox` 独立运行 GUI 软件与真 GPU Chrome（0 前台打扰）；**`window_control`** 通过 UIA + `PrintWindow` 静默操作后台窗口；物理输入默认上锁防打扰 |
| **浏览器 Computer Use (1)** | `browser_control` | 默认 `mode="headless"` 静默无窗，支持 `mode="sandbox"` 隐藏桌面真 GPU Chrome；Set-of-Mark `[1][2][3]`、20 步连招、JS 报错与 `dom_audit`、2x Retina 视口模拟 |
| **派活与排障 (2)** | `dispatch_antigravity` `hub_logs` | 可选派发大型工程给本机 CLI 代理异步执行；随时查询带 `req_id` 与耗时的结构化运行日志 |

---

## 极速上手（3 步零命令行，2 分钟完成）

> 全程**无需安装 Node.js / Go / Python**，无需手动编辑 `config.json`！

### 第 1 步：一键免费部署永久 Cloudflare 隧道
点击下方按钮登录免费 Cloudflare 账号（**无需购买域名**），填写自定义口令（`RELAY_ADMIN_TOKEN`）并部署：

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/shamisen-dev/gemini-mcp-hub/tree/main/cf-worker" target="_blank">
    <img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare" />
  </a>
</p>

部署完成后记下你的永久网址（形如 `https://gemini-mcp-relay.<subdomain>.workers.dev`）和刚才填的口令。

### 第 2 步：下载程序，双击打开自动配置
1. 前往 [GitHub Releases](https://github.com/shamisen-dev/gemini-mcp-hub/releases) 下载 `gemini-mcp-hub-windows-amd64.exe`（放到固定文件夹，例如 `D:\Tools\gemini-mcp-hub\`）。
2. **直接双击运行**——自动藏进右下角系统托盘并打开本机控制台（`http://127.0.0.1:28791`）：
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
- **敏感路径按段硬拦截 + 输出脱敏**：按路径段精确禁止读写 `.ssh`、`.aws`、`.gnupg`、`.kube`、`.azure`、多浏览器凭证数据库及自身 `config.json`；内置 Secret Shield 自动脱敏常见 API Key、Token 与私钥。
- **高危命令服务端二次确认 + 浏览器 SSRF 防护**：`run_shell` / `terminal_session` / `run_script` / `manage_process` 命中破坏性命令（`rm -rf`、`Remove-Item -Recurse`、`format`、`reg delete`、`curl | iex` 等）时自动拦截并返回 `[needs_confirmation]`，需用户明确同意才可执行；`browser_control` 拦截危险协议（`file://` / `javascript:` / `chrome://`）与局域网/云元数据地址，同时默认放行 `127.0.0.1` / `localhost` 方便本地网页预览测试。
- **控制台严格回环与同源隔离**：`:28791` 仅监听 `127.0.0.1` 并严格校验 `Host`、`Origin` 与 WebSocket 来源，绝不暴露到公网隧道；支持一键切换只读守护、禁用终端、逐项工具开关及密钥重置。

---

## 常见问题（FAQ）

1. **在哪填入第 1 步的 Cloudflare 网址和口令？**
   - `v2.3+` 首次打开控制台（`http://127.0.0.1:28791`）会自动展开右上角 **「偏好与安全」** 抽屉并聚焦到顶部的 **「CLOUDFLARE 永久隧道」** 配置卡；之后随时可点主舞台的 **「修改隧道」** 或右上角 **「偏好与安全」** 修改，保存即热重连。
2. **Cloudflare 部署完怎么确认 Worker 跑起来了？**
   - 浏览器直接访问 `https://你的地址/__relay/status`，看到 `{"ok":true,"connected":false,"tunnels":0}` 即说明 Worker 部署成功（本地 exe 连上后会变为 `"connected":true`）。
   - 如果一键部署时漏填了 `RELAY_ADMIN_TOKEN`，可在 Cloudflare 后台进入该 Worker → **Settings → Variables and Secrets → Add**，类型选 **Secret**、名称填 `RELAY_ADMIN_TOKEN` 后重新部署。
   - 国内网络本机连 `*.workers.dev` 建议保持代理开启（或在 Cloudflare 绑定自己的自定义域）。
3. **在 Gemini 网页版里怎么触发本机工具？**
   - 需使用支持「关联应用（Connected Apps）」「Skill」与「任务（Tasks）」模式的 Gemini 账号。
   - 切到 **「任务」模式**，首条消息敲两个 `@`：`@antigravity-local-agent @Gemini Local Master Hub` 再直接用自然语言提需求即可。

---

## 常用 CLI 命令

```powershell
.\gemini-mcp-hub.exe doctor   # 检查本机与 Cloudflare 远端连通性
.\gemini-mcp-hub.exe logs     # 查看最近 50 条运行日志
.\gemini-mcp-hub.exe version  # 查看版本号
```

## 致谢

感谢 [@LOVE-Kumiko](https://github.com/LOVE-Kumiko) 在 [PR #2](https://github.com/shamisen-dev/gemini-mcp-hub/pull/2) 中贡献的安全加固与隧道稳定性思路（管理接口同源校验、高危命令二次确认、大请求体分块隧道、敏感路径精确拦截与 `undo_last_edit` 等）。

## License

[MIT](./LICENSE)
