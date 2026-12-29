<p align="right">
  <a href="./README.md">简体中文</a> | <strong>English</strong>
</p>

<div align="center">

<img src="./internal/admin/gemini-chan.png" width="108" height="108" alt="Gemini MCP Hub" />

# Gemini MCP Hub v2.6.0

**Zero-Dependency Go Single-Binary MCP Server — Give Gemini Web, Desktop & Mobile Full Local Dev & Zero-Interference Computer Use on Windows**

<p>
  <strong>~9.4 MB</strong> single <code>.exe</code> · <strong>&lt; 2 MB</strong> idle RAM · Free permanent Cloudflare Workers tunnel<br/>
  35+ native &amp; custom MCP tools · 7 bright animated themes · Floating Gemini Web project workspace, live progress &amp; choice cards
</p>

<p>
  <a href="./docs/SKILL-PROMPT.md">Recommended Gemini Skill Prompt</a> ·
  <a href="./cf-worker/worker.js">Cloudflare Worker Relay</a> ·
  <a href="https://github.com/LOVE-Kumiko/gemini-mcp-hub/releases">Download v2.6.0 Releases</a>
</p>

</div>

---

## ✨ New in v2.6.0

- **Per-project security policy**: project-scoped tool presets and command policies (allowlist, confirmation, read-only mode), with effective values visible in settings.
- **Audit timeline**: the dashboard now shows a tool-call audit timeline (tool, duration, workspace, error summary) with redacted output.
- **Public tunnel circuit breaker**: one click drops the live tunnel and blocks reconnects until the breaker expires.
- **Automatic media compression**: image reads and previews are compressed according to config; transparency and animated images are kept as-is.
- **Hot-reloading selectors**: Gemini web selectors edited in the dashboard take effect within ~8 seconds without reloading the extension.
- **Update check**: one-click check of GitHub Releases from the dashboard.

## 📦 v2.5.0 recap

> **Security & stability fixes**: this repository includes security and stability fixes on top of v2.0, current version v2.6.0. Full notes: [FIXES.md](./FIXES.md).

### Fix Summary

- **Security**: same-origin checks for admin APIs and `/live`, wildcard CORS removed, tunnel URL must be `https://`, `/health` minimized, sensitive path detection rewritten, custom tool and read-only constraints, tighter default workspace, shell disabled by default (`disableShell: true`); destructive commands in `run_shell` / `run_script` / `terminal_session` / `manage_process` require `confirm: true`; `browser_control` blocks loopback/private/link-local URLs by default (`browserBlockPrivate`, allowlist via `browserAllowedHosts`).
- **Stability**: removed the 24MB memory cap and frequent GC/`TrimWorkingSet`; fixed Worker streaming responses and chunked request bodies; terminal timeouts drain output and include a `close` hint; `edit_file` adds optional `replace_all` (default `false`); `delete_file` errors when the recycle bin fails; `read_file` stops at `end_line`.
- **Tool presets**: one-click presets in the dashboard (Writing / Coding / Full, `POST /api/tools/preset`); custom tools are always kept.
- **Tests**: 7 new test files; `go build ./...`, `go vet ./...`, `go test ./...`, and `node --check cf-worker/worker.js` all pass.

## Visual Showcase

> Runs strictly on loopback (left-click the Windows system tray icon to open), featuring **7 bright, animated themes** synced live across the Dashboard, `/live` monitor, and the Gemini Web companion extension.

<p align="center">
  <img src="./docs/screenshots/dashboard-windchime.png" alt="Gemini MCP Hub - Summer Windchime Theme" width="100%" />
</p>

| Coastal Station Theme & Permanent Relay Status | Floating Gemini Web Project Workspace & Live Progress Card |
| :---: | :---: |
| <img src="./docs/screenshots/dashboard-station.png" alt="Gemini MCP Hub - Coastal Station Theme" width="100%" /> | <img src="./docs/screenshots/gemini-sidebar.png" alt="Floating Gemini Web Project Sidebar and Live Progress Card" width="100%" /> |

| Project-Classified Media Gallery (Batch Recycle Bin / Compare) | Native Tool Toggles & Custom MCP Tool Studio |
| :---: | :---: |
| <img src="./docs/screenshots/media-gallery.png" alt="Project-Classified Local Media Gallery" width="100%" /> | <img src="./docs/screenshots/custom-tools.png" alt="Native Tool Toggles and Custom MCP Tools" width="100%" /> |

<p align="center">
  <img src="./docs/screenshots/sandbox-live.png" alt="Background Isolated Sandbox Browser Monitor" width="100%" />
</p>

---

## Core Features

- **7 Bright Animated Themes & Theme-Matched Motion System**: Complete UI redesign across Dashboard, `/live`, media viewer, and Chrome/Edge sidebar with 7 selectable daylight themes, custom theme transition curtains, sliding navigation indicator, 60fps pointer-reactive ambient canvas physics, and theme-matched delete exit animations (`prefers-reduced-motion` aware).
- **Floating Capsule Project Workspace for Gemini Web (`chrome-extension/`)**: Organize Gemini conversations into local project folders right beside Gemini Web; click `+` to open a new chat directly in Tasks mode and auto-file it into the project; switching projects automatically syncs the active local workspace with optional **Active Workspace Write Lock**.
- **Antigravity-Style Live Progress & Interactive Choice Cards + Turbo Mode**: Built-in `update_progress` (live collapsible step checklist) and `ask_user_choice` (clickable single/multi-select cards with custom notes), paired with **Turbo / Balanced / Confirm** execution modes and optional web tool-dialog auto-approval.
- **Project-Classified Media Artifact Gallery**: Automatically groups local images, videos, and audio by registered project folder; supports **batch selection & deletion** (remove from gallery vs. safe Windows Recycle Bin), 1-click prune of missing files, foreground File Explorer reveal (`SHOpenFolderAndSelectItems`), fullscreen zoom/pan lightbox, 1-click image clipboard copy, and dual-image split-slider comparison.
- **Per-Tool Enable/Disable & Custom MCP Tool Studio**: Toggle any of the 35 built-in native tools on or off without restarting, and visually author, test-run, and persist your own custom **PowerShell**, **Windows CMD**, or **HTTP** MCP tools with typed JSON Schema parameters — immediately available to Gemini!
- **Chinese Tool Titles**: All 35 built-in tool `annotations.title` values are localized to Chinese, so Gemini's connector permission list and tool cards display Chinese names.
- **Zero-Interference Background Computer Use (`/live`)**: Runs GUI apps and full GPU Chrome inside Windows kernel hidden desktop `WinSta0\GeminiSandbox` (zero foreground disruption), with WebSocket HD/PNG streaming, touchscreen takeover, multi-tab dock, and Document PiP.

---

## Architecture

```mermaid
flowchart LR
  G["Gemini Web / Desktop / Mobile<br/>+ Floating Project Workspace Extension"] -- "HTTPS MCP (Streamable HTTP POST)" --> CF["Cloudflare Workers + SQLite Durable Object<br/>Permanent *.workers.dev"]
  CF <-- "Persistent WSS Tunnel (15s ping / instant wake reconnect)" --> HUB["gemini-mcp-hub.exe (Single Native Go Process)"]
  HUB --> T1["Files / Parallel Search / Checkpoints & Git"]
  HUB --> T2["Auto-Background Shell / Persistent Terminal / Custom Tools"]
  HUB --> T3["Isolated Sandbox Desktop / Background UIA / Media Gallery"]
  HUB --> T4["Headless & Sandbox Browser CDP Set-of-Mark"]
  HUB --> UI["Loopback Dashboard<br/>7 Animated Themes + /live Monitor + System Tray"]
```

---

## Quick Start (3 Steps · Zero CLI Required)

> **No Node.js, Go, Python, or manual JSON editing needed.**

### Step 1: 1-Click Deploy Your Free Permanent Cloudflare Relay
Click below, sign in to your free Cloudflare account (**no custom domain needed**), enter a token for `RELAY_ADMIN_TOKEN`, and click **Deploy**:

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/LOVE-Kumiko/gemini-mcp-hub/tree/main/cf-worker" target="_blank">
    <img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare" />
  </a>
</p>

Copy your permanent URL (e.g. `https://gemini-mcp-relay.<your-subdomain>.workers.dev`) and the token you chose.

### Step 2: Download & Double-Click `gemini-mcp-hub-windows-amd64.exe`
1. Download `gemini-mcp-hub-windows-amd64.exe` from [GitHub Releases](https://github.com/LOVE-Kumiko/gemini-mcp-hub/releases) into a permanent folder.
2. **Double-click it** — it starts silently in the Windows System Tray (no console window) and opens the local dashboard:
   - Enter your Cloudflare relay URL & token and connect.
   - Open **Preferences & Security** to enable **Start on Windows Login** and register your project folders.
   - *(Optional)* Click **Open Browser Extension Folder** and load it in `edge://extensions` or `chrome://extensions` (Developer Mode) to unlock the floating Gemini Web Project Workspace, live progress/choice cards, and `Alt+G` live monitor side panel.

### Step 3: Paste 1 URL into Gemini
1. Click **Copy Endpoint** on the dashboard main stage.
2. Open **Gemini Web/Desktop → Settings → Connected Apps (Connectors) → `+ Custom`**, paste the URL (leave OAuth Client ID & Secret blank), save, and set tools to **Allow**.
3. Switch new chats to **Tasks mode** (or click `+` next to any project in the sidebar to open Tasks mode & auto-file automatically). Optionally create a Gemini Skill using [docs/SKILL-PROMPT.md](./docs/SKILL-PROMPT.md).

<details>
<summary>Advanced: CLI Worker Deployment & Building from Source</summary>

```powershell
# Deploy Cloudflare relay via Wrangler CLI
cd cf-worker
npx wrangler login
npx wrangler deploy
npx wrangler secret put RELAY_ADMIN_TOKEN

# Build single-binary Windows executable from source (Go 1.24+)
go build -trimpath -ldflags="-s -w -H=windowsgui" -o gemini-mcp-hub.exe ./cmd/mcp-hub
```
</details>

---

## Security Model

- **Strict Directory Whitelist & Active Workspace Write Lock**: Blocks paths outside `allowedRoots`, symlink escapes, UNC/device prefixes (`\\?\`), and NTFS Alternate Data Streams (`::$DATA`). With Workspace Write Lock enabled, AI writes are strictly confined to the active project folder.
- **Sensitive Path Protection & Secret Shield**: Hard-blocks `.ssh`, `.aws`, `.gnupg`, browser credential databases, and `config.json`; automatically redacts API keys, tokens, and private keys in tool outputs and logs.
- **Loopback-Only Dashboard**: binds strictly to loopback with `Host` validation and is never exposed through the tunnel. Includes Read-Only Mode, Disable Shell, per-tool enable/disable switches, and 2-click Secret URL Rotation.

---

## Common CLI Commands

```powershell
.\gemini-mcp-hub.exe doctor   # Verify local MCP & remote Cloudflare tunnel health
.\gemini-mcp-hub.exe logs     # View the latest 50 runtime log entries
.\gemini-mcp-hub.exe version  # Print binary version
```

## License

[MIT](./LICENSE)
