(() => {
  if (window.__gmhProjectSidebarLoaded) return;
  window.__gmhProjectSidebarLoaded = true;

  const SIDEBAR_W = 228;
  const DOCK_PAD = 246;
  const COLORS = ["#0ea5e9", "#10b981", "#f43f5e", "#f59e0b", "#6366f1", "#14b8a6", "#ec4899"];
  const PENDING_KEY = "gmh_pending_project_v1";
  const PREFS_KEY = "gmh_sidebar_prefs_v1";
  const CACHE_KEY = "gmh_projects_cache_v1";
  const SELECTORS_CACHE_KEY = "gmh_ext_selectors_v1";

  const DEFAULT_SELECTORS = {
    conversationTitle: ["h1", ".conversation-title", "[data-test-id='conversation-title']", ".query-text"],
    composerInput: [".ql-editor[contenteditable='true']", "rich-textarea [contenteditable='true']", "div[contenteditable='true'][role='textbox']", "textarea"],
    dialogContainers: ["[role='dialog']", ".mat-mdc-dialog-container", "[data-test-id*='mcp']", "[data-test-id*='tool-confirmation']", "[data-test-id*='consent']"],
    actionButtons: ["button", "[role='tab']", "[role='radio']", "[role='button']"]
  };
  let extSelectors = { ...DEFAULT_SELECTORS };

  function selList(key) {
    const arr = extSelectors && Array.isArray(extSelectors[key]) && extSelectors[key].length
      ? extSelectors[key]
      : DEFAULT_SELECTORS[key] || [];
    return arr;
  }

  function queryFirstByKey(key) {
    for (const sel of selList(key)) {
      try {
        const el = document.querySelector(sel);
        if (el) return el;
      } catch (e) {}
    }
    return null;
  }

  function queryAllByKey(key) {
    const out = [];
    const seen = new Set();
    for (const sel of selList(key)) {
      try {
        for (const el of document.querySelectorAll(sel)) {
          if (!seen.has(el)) {
            seen.add(el);
            out.push(el);
          }
        }
      } catch (e) {}
    }
    return out;
  }

  async function loadExtSelectors() {
    try {
      const cached = await storageGet([SELECTORS_CACHE_KEY]);
      if (cached && cached[SELECTORS_CACHE_KEY] && typeof cached[SELECTORS_CACHE_KEY] === "object") {
        extSelectors = { ...DEFAULT_SELECTORS, ...cached[SELECTORS_CACHE_KEY] };
      }
    } catch (e) {}
    try {
      const resp = await hubFetch("/api/ext/selectors", "GET", undefined, 3000);
      const data = resp && (resp.data || resp);
      if (resp && resp.ok && data && data.selectors && typeof data.selectors === "object") {
        extSelectors = { ...DEFAULT_SELECTORS, ...data.selectors };
        storageSet({ [SELECTORS_CACHE_KEY]: data.selectors });
      }
    } catch (e) {}
  }

  let state = {
    hubOnline: false,
    activeProjectId: "",
    defaultWorkspaceDir: "",
    workspaceLock: true,
    executionMode: "balanced",
    autoApproveWeb: false,
    uiTheme: "windchime",
    projects: []
  };
  let wfState = {
    progress: null,
    pendingChoices: []
  };
  let progCollapsed = false;
  let choiceDrafts = {};
  let prefs = {
    open: true,
    dockPush: window.innerWidth >= 1120,
    handleTop: 42 // % of viewport height
  };
  let searchQuery = "";
  let searchOpen = false;
  let currentChat = { chatId: "", title: "", url: "" };
  let activeModal = null; // null | "create" | "edit" | "discover" | "scan"
  let editProjectId = "";
  let discoverList = [];
  let scannedChats = [];
  let scanTargetProjId = "";
  let draggingChatId = "";
  let toastTimer = null;

  // ---------------- Messaging Bridge to Service Worker ----------------
  function hubFetch(path, method = "GET", body = undefined, timeoutMs = 6000) {
    return new Promise((resolve) => {
      try {
        chrome.runtime.sendMessage({ type: "hub_fetch", path, method, body, timeoutMs }, (resp) => {
          if (chrome.runtime.lastError || !resp) {
            resolve({ ok: false, error: chrome.runtime.lastError ? chrome.runtime.lastError.message : "no response" });
            return;
          }
          resolve(resp);
        });
      } catch (e) {
        resolve({ ok: false, error: String(e) });
      }
    });
  }

  function storageGet(keys) {
    return new Promise((resolve) => {
      try {
        chrome.storage.local.get(keys, (res) => resolve(res || {}));
      } catch (e) {
        resolve({});
      }
    });
  }

  function storageSet(obj) {
    try { chrome.storage.local.set(obj); } catch (e) {}
  }

  function esc(s) {
    return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  // ---------------- Gemini Page Detection Helpers ----------------
  function getAccountPrefix() {
    const m = location.pathname.match(/^(\/u\/\d+)\//);
    return m ? m[1] : "";
  }

  function findSafeGeminiLinkByPath(targetPath) {
    const normTarget = String(targetPath || "").replace(/\/+$/, "");
    for (const a of document.querySelectorAll("a[href]")) {
      try {
        const u = new URL(a.href, location.origin);
        if (u.origin !== location.origin) continue;
        if (u.pathname.replace(/\/+$/, "") !== normTarget) continue;
        const aria = (a.getAttribute("aria-label") || "").toLowerCase();
        if (aria.includes("google") && (aria.includes("account") || aria.includes("账号") || aria.includes("账户"))) continue;
        if (a.closest("#gb, [data-ogsr-up], .gb_b, .gb_A, header")) continue;
        return a;
      } catch (e) {}
    }
    return null;
  }

  function navigateGeminiTo(targetUrl) {
    let targetPath = "";
    try {
      const u = new URL(targetUrl, location.origin);
      if (u.origin !== location.origin) { location.href = targetUrl; return; }
      targetPath = u.pathname;
    } catch (e) {
      location.href = targetUrl;
      return;
    }
    const normTarget = targetPath.replace(/\/+$/, "");
    if (location.pathname.replace(/\/+$/, "") === normTarget) return;

    const safeLink = findSafeGeminiLinkByPath(targetPath);
    if (safeLink && safeLink.offsetParent !== null) {
      safeLink.click();
      setTimeout(() => {
        if (location.pathname.replace(/\/+$/, "") !== normTarget) {
          location.href = targetUrl;
        }
      }, 220);
      return;
    }
    location.href = targetUrl;
  }

  function detectCurrentChat() {
    const m = location.pathname.match(/(?:\/app|\/agent|\/task)\/([a-zA-Z0-9_-]{6,})/);
    const chatId = m ? m[1] : "";
    let title = "";
    if (chatId) {
      // Strictly match same-origin conversation link (never accounts.google.com avatar links!)
      const link = findSafeGeminiLinkByPath(location.pathname)
        || findSafeGeminiLinkByPath(`${getAccountPrefix()}/app/${chatId}`)
        || findSafeGeminiLinkByPath(`/app/${chatId}`);
      if (link) {
        const txt = (link.textContent || "").replace(/\s+/g, " ").trim();
        if (txt && txt.length >= 2) title = txt;
      }
      if (!title) {
        const rawTitle = (document.title || "").replace(/\s*[-–—|]\s*(Google\s*)?Gemini\s*$/i, "").trim();
        if (rawTitle && !/^(Google\s*)?Gemini$/i.test(rawTitle)) title = rawTitle;
      }
      if (!title) {
        const h = queryFirstByKey("conversationTitle");
        if (h) {
          const t = (h.textContent || "").replace(/\s+/g, " ").trim();
          if (t && t.length >= 2) title = t.slice(0, 60);
        }
      }
      if (!title) title = "Gemini 对话 " + chatId.slice(0, 8);
    }
    return {
      chatId,
      title: title.slice(0, 80),
      url: chatId ? (location.origin + location.pathname) : location.href
    };
  }

  function findChatOwner(chatId) {
    if (!chatId) return null;
    for (const p of state.projects) {
      if ((p.chats || []).some((c) => c.chatId === chatId)) return p;
    }
    return null;
  }

  function detectTheme() {
    try {
      const bg = getComputedStyle(document.body).backgroundColor || "";
      const m = bg.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);
      if (m) {
        const lum = 0.299 * Number(m[1]) + 0.587 * Number(m[2]) + 0.114 * Number(m[3]);
        return lum < 140 ? "dark" : "light";
      }
    } catch (e) {}
    return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
  }

  function getPendingNewChat() {
    try {
      const raw = sessionStorage.getItem(PENDING_KEY);
      if (!raw) return null;
      const obj = JSON.parse(raw);
      if (!obj || !obj.projectId || Date.now() - (obj.ts || 0) > 30 * 60 * 1000) {
        sessionStorage.removeItem(PENDING_KEY);
        return null;
      }
      return obj;
    } catch (e) {
      return null;
    }
  }

  function setPendingNewChat(proj, opts) {
    try {
      if (!proj) sessionStorage.removeItem(PENDING_KEY);
      else sessionStorage.setItem(PENDING_KEY, JSON.stringify({
        projectId: proj.id,
        projectName: proj.name,
        projectPath: proj.path || "",
        wantTaskMode: !!(opts && opts.wantTaskMode),
        ts: Date.now()
      }));
    } catch (e) {}
  }

  function findGeminiNewChatTrigger() {
    const byAttr = document.querySelector(
      "button[data-test-id='new-chat-button'], a[data-test-id='new-chat-button'], button[aria-label='发起新对话'], button[aria-label='New chat'], a[aria-label='发起新对话'], a[aria-label='New chat']"
    );
    if (byAttr && byAttr.offsetParent !== null && !byAttr.closest("#gb, header")) return byAttr;

    const candidates = document.querySelectorAll("button, a, [role='button']");
    for (const el of candidates) {
      if (el.offsetParent === null || el.closest("#gb, header")) continue;
      const txt = (el.textContent || "").replace(/\s+/g, " ").trim();
      if (txt === "发起新对话" || txt === "New chat" || txt === "新对话") {
        return el;
      }
    }
    return findSafeGeminiLinkByPath(`${getAccountPrefix()}/app`) || findSafeGeminiLinkByPath("/app");
  }

  function tryActivateGeminiTaskMode(maxAttempts = 18) {
    let attempts = 0;
    const tick = () => {
      attempts++;
      const btns = Array.from(queryAllByKey("actionButtons"));
      const taskBtn = btns.find((el) => {
        if (el.offsetParent === null || el.closest("#gb, header")) return false;
        const t = (el.textContent || "").replace(/\s+/g, " ").trim();
        if (t !== "任务" && t !== "Task" && t !== "Tasks") return false;
        const parentTxt = (el.parentElement?.textContent || "").replace(/\s+/g, " ");
        return parentTxt.includes("对话") || parentTxt.includes("Chat");
      });
      if (taskBtn) {
        const alreadyActive =
          taskBtn.getAttribute("aria-selected") === "true" ||
          taskBtn.getAttribute("aria-pressed") === "true" ||
          taskBtn.getAttribute("aria-checked") === "true" ||
          taskBtn.classList.contains("active") ||
          taskBtn.classList.contains("selected") ||
          taskBtn.classList.contains("mdc-tab--active");
        if (!alreadyActive) {
          taskBtn.click();
        }
        setTimeout(() => {
          const ed = queryFirstByKey("composerInput");
          if (ed) ed.focus();
        }, 120);
        const curP = getPendingNewChat();
        if (curP && curP.wantTaskMode) {
          curP.wantTaskMode = false;
          try { sessionStorage.setItem(PENDING_KEY, JSON.stringify(curP)); } catch (e) {}
        }
        return;
      }
      if (attempts < maxAttempts) {
        setTimeout(tick, 220);
      }
    };
    setTimeout(tick, 180);
  }

  // ---------------- Host Container + Dock Push Style ----------------
  const dockStyle = document.createElement("style");
  dockStyle.id = "gmh-project-dock-style";
  dockStyle.textContent = `
    html.gmh-proj-docked body {
      padding-left: ${DOCK_PAD}px !important;
      box-sizing: border-box !important;
      transition: padding-left 0.24s cubic-bezier(0.22, 1, 0.36, 1) !important;
    }
  `;
  (document.head || document.documentElement).appendChild(dockStyle);

  const host = document.createElement("div");
  host.id = "gmh-project-sidebar-host";
  host.style.cssText = "position:fixed;left:0;top:0;z-index:2147483000;pointer-events:none;width:0;height:0;";
  document.documentElement.appendChild(host);
  const shadow = host.attachShadow({ mode: "open" });

  const iconUrl = chrome.runtime.getURL("icon.png");

  shadow.innerHTML = `
<style>
  :host { all: initial; }
  .root, .root[data-theme="windchime"] {
    --bg: #F6FBF9;
    --surface: #FFFFFF;
    --soft: #ECF6F4;
    --soft-hi: #DFF0EC;
    --border: rgba(34, 160, 144, 0.18);
    --border-hi: rgba(34, 160, 144, 0.36);
    --ink: #16322D;
    --ink-2: #4B6A63;
    --ink-3: #7A9790;
    --accent: #22A090;
    --btn-bg: #22A090;
    --btn-fg: #FFFFFF;
    --accent-soft: #E5F6F3;
    --ok: #16A34A;
    --err: #DC2626;
    --shadow: 8px 0 28px rgba(28, 92, 82, 0.09);
    --input-bg: #F4FAF8;
    --sb-ease: cubic-bezier(0.22, 1, 0.36, 1); --sb-ms: 340ms; --sb-pill-r: 999px;
    font: 13px/1.5 "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei UI", "Inter", system-ui, sans-serif;
    color: var(--ink);
  }
  .root[data-theme="ukiyo"] {
    --bg: #FBF8F0; --surface: #FFFDF8; --soft: #F1EDE2; --soft-hi: #E6E1D3;
    --border: rgba(27,77,126,0.18); --border-hi: rgba(27,77,126,0.38);
    --ink: #16304B; --ink-2: #4B6680; --ink-3: #7B92A8;
    --accent: #1B4D7E; --btn-bg: #1B4D7E; --btn-fg: #FFFDF8; --accent-soft: #E6F0F5; --input-bg: #F5F1E6;
    --sb-ease: cubic-bezier(0.16, 1, 0.3, 1); --sb-ms: 380ms; --sb-pill-r: 12px;
  }
  .root[data-theme="mincho"] {
    --bg: #F4F5F7; --surface: #FFFFFF; --soft: #ECEEF2; --soft-hi: #E1E4EB;
    --border: rgba(18,21,28,0.14); --border-hi: rgba(18,21,28,0.32);
    --ink: #12151C; --ink-2: #525C6E; --ink-3: #838C9C;
    --accent: #1D5BD6; --btn-bg: #1D5BD6; --btn-fg: #FFFFFF; --accent-soft: #EBF1FC; --input-bg: #F1F3F6;
    --sb-ease: cubic-bezier(0.2, 0, 0, 1); --sb-ms: 170ms; --sb-pill-r: 6px;
  }
  .root[data-theme="stained"] {
    --bg: #F9F6EE; --surface: #FFFDF8; --soft: #F0ECE0; --soft-hi: #E6E0D0;
    --border: rgba(31,49,66,0.16); --border-hi: rgba(212,154,58,0.52);
    --ink: #1F3142; --ink-2: #546B7E; --ink-3: #8498A8;
    --accent: #2A9D8F; --btn-bg: #1E6FD9; --btn-fg: #FFFFFF; --accent-soft: #E9F5F3; --input-bg: #F4F0E6;
    --sb-ease: cubic-bezier(0.25, 0.9, 0.35, 1); --sb-ms: 380ms; --sb-pill-r: 16px;
  }
  .root[data-theme="manga"] {
    --bg: #FBF9F5; --surface: #FFFFFF; --soft: #EFF5FF; --soft-hi: #E0ECFF;
    --border: rgba(30,58,138,0.22); --border-hi: #1E3A8A;
    --ink: #14223B; --ink-2: #475569; --ink-3: #7A89A0;
    --accent: #1E6BFF; --btn-bg: #1E6BFF; --btn-fg: #FFFFFF; --accent-soft: #E8F1FF; --input-bg: #F6F9FF;
    --sb-ease: cubic-bezier(0.85, 0, 0.15, 1); --sb-ms: 140ms; --sb-pill-r: 8px;
  }
  .root[data-theme="ramune"] {
    --bg: #F0FAFF; --surface: #FFFFFF; --soft: #E6F6FE; --soft-hi: #D6EFFD;
    --border: #C2E5FA; --border-hi: #38BDF8;
    --ink: #0F2C59; --ink-2: #3E628E; --ink-3: #7799C0;
    --accent: #1A66E5; --btn-bg: #1A66E5; --btn-fg: #FFFFFF; --accent-soft: #E2F4FF; --input-bg: #F2FAFF;
    --sb-ease: cubic-bezier(0.34, 1.48, 0.64, 1); --sb-ms: 340ms; --sb-pill-r: 999px;
  }
  .root[data-theme="station"] {
    --bg: #F5FAFF; --surface: #FFFFFF; --soft: #EAF3FC; --soft-hi: #DCEBFA;
    --border: rgba(22,119,217,0.20); --border-hi: #1677D9;
    --ink: #102542; --ink-2: #4A668A; --ink-3: #7C95B4;
    --accent: #1677D9; --btn-bg: #1677D9; --btn-fg: #FFFFFF; --accent-soft: #E8F3FF; --input-bg: #F2F7FD;
    --sb-ease: cubic-bezier(0.12, 0.88, 0.24, 1); --sb-ms: 320ms; --sb-pill-r: 999px;
  }
  * { box-sizing: border-box; margin: 0; padding: 0; }
  .ico { width: 14px; height: 14px; flex-shrink: 0; display: inline-block; }

  /* COLLAPSED FLOATING PILL HANDLE */
  .handle {
    position: fixed; left: 8px; top: 42%; transform: translateY(-50%);
    pointer-events: auto; cursor: pointer; user-select: none;
    display: flex; flex-direction: column; align-items: center; gap: 7px;
    padding: 10px 6px; width: 34px;
    background: color-mix(in srgb, var(--surface) 92%, var(--bg) 8%); color: var(--ink);
    backdrop-filter: blur(16px);
    border: 1px solid var(--border-hi);
    border-radius: 999px; box-shadow: 0 6px 20px rgba(18, 42, 68, 0.10);
    transition: transform 0.22s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.18s, box-shadow 0.2s;
  }
  .handle:hover { transform: translate(3px, -50%) scale(1.03); box-shadow: 0 8px 24px rgba(18, 42, 68, 0.14); }
  .handle.hidden { opacity: 0; pointer-events: none; transform: translate(-120%, -50%); }
  .handle-lbl { writing-mode: vertical-rl; font: 700 11px/1 inherit; letter-spacing: 2px; color: var(--ink-2); }
  .handle-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--accent); animation: gmhBreath 2.8s ease-in-out infinite; }

  /* FLOATING CAPSULE SIDEBAR PANEL */
  .sidebar {
    position: fixed; left: 10px; top: 10px; bottom: 10px; width: ${SIDEBAR_W}px;
    pointer-events: auto; display: flex; flex-direction: column;
    background: color-mix(in srgb, var(--bg) 92%, #FFFFFF 8%); color: var(--ink);
    backdrop-filter: blur(22px) saturate(1.15);
    border: 1px solid var(--border);
    border-radius: 22px;
    box-shadow: 0 10px 34px rgba(18, 45, 74, 0.08), 0 1px 3px rgba(18, 45, 74, 0.04);
    transform: translateX(0);
    transition: transform 0.26s cubic-bezier(0.22, 1, 0.36, 1), background 0.3s ease, border-color 0.3s ease;
    overflow: hidden;
  }
  .sidebar::before {
    content: ""; position: absolute; left: 20px; right: 20px; top: 0; height: 2px;
    background: linear-gradient(90deg, transparent, var(--accent), transparent);
    opacity: 0.55; pointer-events: none; z-index: 2;
  }
  .sidebar.closed { transform: translateX(calc(-100% - 22px)); pointer-events: none; }

  .hd {
    display: flex; align-items: center; justify-content: space-between; gap: 6px;
    padding: 13px 12px 8px; background: transparent; flex-shrink: 0;
    position: relative;
  }
  .brand { display: flex; align-items: center; gap: 7px; min-width: 0; }
  .brand-emblem {
    width: 26px; height: 26px; border-radius: 10px; flex-shrink: 0;
    background: var(--accent-soft); display: grid; place-items: center;
    position: relative; overflow: visible; cursor: pointer;
    transition: transform 0.24s cubic-bezier(0.34, 1.56, 0.64, 1), background 0.25s;
  }
  .brand-emblem:hover { transform: scale(1.08); }
  .brand-emblem::after {
    content: ""; position: absolute; inset: -2px; border-radius: 12px;
    border: 1.5px solid var(--accent); opacity: 0; pointer-events: none;
  }
  .brand-emblem.pulse svg { animation: gmhStarBurst 0.44s cubic-bezier(0.22, 1, 0.36, 1); }
  .brand-emblem.pulse::after { animation: gmhRipple 0.52s ease-out; }
  .emblem-sway { transform-origin: 12px 3px; animation: gmhSway 4.4s ease-in-out infinite; }
  .emblem-bob { animation: gmhBob 3.2s ease-in-out infinite; }
  .emblem-spin-slow { transform-origin: 12px 12px; animation: gmhSpinSlow 16s linear infinite; }
  @keyframes gmhSway { 0%,100% { transform: rotate(-6deg); } 50% { transform: rotate(6deg); } }
  @keyframes gmhBob { 0%,100% { transform: translateY(0px); } 50% { transform: translateY(-2px); } }
  @keyframes gmhSpinSlow { to { transform: rotate(360deg); } }
  @keyframes gmhStarBurst { 0% { transform: scale(0.82) rotate(-28deg); } 55% { transform: scale(1.2) rotate(12deg); } 100% { transform: scale(1) rotate(0deg); } }
  @keyframes gmhRipple { 0% { transform: scale(0.9); opacity: 0.65; } 100% { transform: scale(1.45); opacity: 0; } }
  @keyframes gmhBreath { 0%,100% { transform: scale(1); opacity: 0.9; } 50% { transform: scale(1.35); opacity: 0.45; } }
  .brand-t { font-weight: 700; font-size: 13.5px; letter-spacing: 0.3px; white-space: nowrap; }
  .online-dot { width: 6px; height: 6px; border-radius: 50%; background: var(--ink-3); flex-shrink: 0; }
  .online-dot.on { background: var(--ok); }

  .hd-acts { display: flex; align-items: center; gap: 2px; }
  .ghost-btn {
    width: 28px; height: 28px; border: 0; border-radius: 999px;
    background: transparent; color: var(--ink-2); cursor: pointer;
    display: inline-flex; align-items: center; justify-content: center;
    transition: background 0.14s, color 0.14s, transform 0.16s cubic-bezier(0.34, 1.56, 0.64, 1);
  }
  .ghost-btn:hover { background: var(--soft); color: var(--ink); transform: scale(1.06); }
  .ghost-btn:active { transform: scale(0.94); }
  .ghost-btn.active { background: var(--accent-soft); color: var(--accent); }
  .btn {
    height: 26px; padding: 0 9px; border-radius: 8px; border: 1px solid var(--border);
    background: var(--surface); color: var(--ink); font: 600 11.5px/1 inherit;
    display: inline-flex; align-items: center; justify-content: center; gap: 4px;
    cursor: pointer; transition: background 0.12s, border-color 0.12s; white-space: nowrap; text-decoration: none;
  }
  .btn:hover { background: var(--soft); border-color: var(--border-hi); }
  .btn.primary { background: var(--btn-bg); border: none; color: var(--btn-fg); font-weight: 700; }
  .btn.primary:hover { opacity: 0.92; }
  .btn.danger { color: var(--err); border-color: rgba(225, 29, 72, 0.28); background: rgba(225, 29, 72, 0.06); }
  .btn.icon { width: 26px; padding: 0; }
  .btn.active { border-color: var(--accent); background: var(--accent-soft); color: var(--accent); }

  /* MERGED '+' QUICK MENU POPOVER */
  .add-menu {
    position: absolute; right: 10px; top: 44px; z-index: 30;
    width: 164px; padding: 4px; border-radius: 10px;
    background: var(--surface); border: 1px solid var(--border-hi);
    box-shadow: 0 12px 28px rgba(15, 35, 55, 0.14);
    display: none; flex-direction: column; gap: 2px;
  }
  .add-menu.show { display: flex; }
  .add-menu button {
    border: 0; background: transparent; color: var(--ink); text-align: left;
    padding: 7px 9px; border-radius: 7px; font: 600 12px/1.2 inherit;
    display: flex; align-items: center; gap: 7px; cursor: pointer;
  }
  .add-menu button:hover { background: var(--soft); }

  .toolbar {
    display: none; align-items: center; gap: 5px; padding: 2px 10px 8px;
    flex-shrink: 0;
  }
  .toolbar.show { display: flex; }
  .inp {
    width: 100%; height: 30px; border-radius: 9px; border: 1px solid var(--border);
    background: var(--surface); color: var(--ink); padding: 0 10px;
    font: 12px/1 inherit; outline: none; transition: border-color 0.13s;
  }
  .inp:focus { border-color: var(--accent); }

  /* ULTRA-SLIM CURRENT CHAT STRIP (ONLY FOR PENDING OR UNFILED) */
  .cur-bar {
    margin: 2px 10px 6px; padding: 7px 9px; border-radius: 10px;
    background: var(--surface); border: 1px solid var(--border);
    display: flex; flex-direction: column; gap: 6px; flex-shrink: 0;
  }
  .cur-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .cur-lbl { font-size: 11px; font-weight: 600; color: var(--ink-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .cur-row { display: flex; align-items: center; gap: 5px; }
  .sel {
    flex: 1; min-width: 0; height: 26px; border-radius: 7px; border: 1px solid var(--border);
    background: var(--input-bg); color: var(--ink); padding: 0 6px; font: 11.5px/1 inherit; outline: none;
  }

  /* AIRY CAPSULE PROJECT TREE + SLIDING ACTIVE PILL */
  .tree {
    position: relative;
    flex: 1; min-height: 0; overflow-y: auto; padding: 2px 8px 10px;
    display: flex; flex-direction: column; gap: 2px;
    scrollbar-width: thin; scrollbar-color: var(--border) transparent;
    -webkit-overflow-scrolling: touch;
  }
  .active-pill {
    position: absolute; left: 8px; right: 8px; top: 0; height: 34px;
    border-radius: var(--sb-pill-r); background: var(--accent-soft);
    box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--accent) 20%, transparent);
    pointer-events: none; z-index: 0; opacity: 0;
    transition: transform var(--sb-ms) var(--sb-ease), height 0.22s ease, opacity 0.18s ease, background 0.25s ease, border-radius 0.22s ease;
  }
  .active-pill.show { opacity: 1; }
  .proj { position: relative; z-index: 1; border-radius: var(--sb-pill-r); border: 1px solid transparent; transition: border-color 0.15s; }
  .proj.dragover { border-color: var(--accent); background: var(--accent-soft); }
  .proj-hd {
    position: relative;
    display: flex; align-items: center; gap: 7px; padding: 7px 10px;
    border-radius: var(--sb-pill-r); cursor: pointer; transition: background 0.14s var(--sb-ease);
  }
  @media (prefers-reduced-motion: reduce) {
    .sidebar, .active-pill, .brand-emblem, .handle, .proj-dot { transition-duration: 0.01ms !important; animation: none !important; }
  }
  .proj-hd:hover { background: color-mix(in srgb, var(--soft) 80%, transparent); }
  .proj.active > .proj-hd:hover { background: transparent; }
  .chev { width: 12px; height: 12px; color: var(--ink-3); transition: transform 0.2s cubic-bezier(0.22, 1, 0.36, 1); flex-shrink: 0; }
  .chev.open { transform: rotate(90deg); }
  .chev-pad { width: 12px; height: 12px; flex-shrink: 0; }
  .proj-dot {
    width: 8px; height: 8px; border-radius: 999px; flex-shrink: 0; opacity: 0.9;
    transition: transform 0.22s cubic-bezier(0.34, 1.56, 0.64, 1), box-shadow 0.22s ease;
  }
  .proj-hd:hover .proj-dot { transform: translateX(2px) scale(1.22); }
  .proj.active > .proj-hd .proj-dot { transform: scale(1.15); box-shadow: 0 0 0 3px color-mix(in srgb, var(--accent) 18%, transparent); }
  .proj.active.running > .proj-hd .proj-dot { animation: gmhBreath 1.8s ease-in-out infinite; }
  .proj-info { flex: 1; min-width: 0; }
  .proj-name-row { display: flex; align-items: center; gap: 6px; }
  .proj-name { font-weight: 500; font-size: 13px; color: var(--ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; transition: color 0.15s; }
  .proj.active > .proj-hd .proj-name { font-weight: 700; color: var(--ink); }
  .cnt-txt {
    font: 500 11px/1 "Cascadia Code", ui-monospace, monospace;
    color: var(--ink-3); flex-shrink: 0; margin-left: auto;
  }
  .proj-acts {
    display: none; align-items: center; gap: 1px; flex-shrink: 0;
  }
  .proj-hd:hover .proj-acts { display: flex; }
  .proj-hd:hover .cnt-txt { display: none; }
  .mini-btn {
    width: 22px; height: 22px; border: 0; border-radius: 999px; background: transparent;
    color: var(--ink-2); cursor: pointer; display: inline-flex; align-items: center; justify-content: center;
    transition: background 0.12s, color 0.12s, transform 0.14s;
  }
  .mini-btn:hover { background: var(--soft-hi); color: var(--ink); transform: scale(1.08); }
  .mini-btn.add:hover { background: var(--accent); color: var(--btn-fg); }
  .mini-btn.del:hover { background: rgba(225, 29, 72, 0.14); color: var(--err); }

  /* CHATS UNDER PROJECT */
  .chats {
    margin: 2px 0 5px 20px; padding-left: 9px;
    border-left: 1.5px solid color-mix(in srgb, var(--border-hi) 65%, transparent);
    display: flex; flex-direction: column; gap: 1px;
    animation: gmhChatsIn 0.2s ease;
  }
  @keyframes gmhChatsIn { from { opacity: 0; transform: translateY(-3px); } to { opacity: 1; transform: translateY(0); } }
  .chat-row {
    display: flex; align-items: center; gap: 6px; padding: 5px 8px;
    border-radius: 10px; cursor: pointer; color: var(--ink-2); transition: background 0.13s, color 0.13s;
  }
  .chat-row:hover { background: var(--soft); color: var(--ink); }
  .chat-row.cur { background: var(--accent-soft); color: var(--ink); font-weight: 600; }
  .chat-title { flex: 1; min-width: 0; font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .chat-acts { display: none; align-items: center; gap: 1px; flex-shrink: 0; }
  .chat-row:hover .chat-acts { display: flex; }

  /* LIVING 7-THEME AMBIENT SCENIC STRIP (ZERO TEXT CLUTTER) */
  .ambient-strip {
    position: relative; height: 34px; width: 100%; flex-shrink: 0;
    pointer-events: none; overflow: hidden;
    -webkit-mask-image: linear-gradient(90deg, transparent 0%, #000 10%, #000 90%, transparent 100%);
    mask-image: linear-gradient(90deg, transparent 0%, #000 10%, #000 90%, transparent 100%);
  }
  .ambient-strip canvas { display: block; width: 100%; height: 100%; }

  .empty-box {
    text-align: center; padding: 24px 14px; display: flex; flex-direction: column;
    align-items: center; gap: 9px; color: var(--ink-2);
  }

  /* SLIM FOOTER */
  .ft {
    padding: 7px 10px; border-top: 1px solid var(--border);
    background: var(--surface); display: flex; flex-direction: column; gap: 6px; flex-shrink: 0;
  }
  .ws-line {
    font: 10.5px/1.3 "Cascadia Code", ui-monospace, monospace; color: var(--ink-3);
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .ft-btns { display: flex; align-items: center; gap: 5px; }

  /* MODAL */
  .modal-bg {
    position: absolute; inset: 0; z-index: 40;
    background: rgba(17, 19, 24, 0.72);
    display: none; align-items: center; justify-content: center; padding: 12px;
  }
  .modal-bg.show { display: flex; }
  .modal {
    width: 100%; max-height: 86%; overflow-y: auto;
    background: var(--surface); border: 1px solid var(--border-hi);
    border-radius: 10px; padding: 12px; display: flex; flex-direction: column; gap: 9px;
    box-shadow: 0 14px 36px rgba(0, 0, 0, 0.35);
  }
  .modal-hd { display: flex; align-items: center; justify-content: space-between; font-weight: 800; font-size: 13px; }
  .field-lbl { font-size: 11px; font-weight: 700; color: var(--ink-2); margin-bottom: 3px; }
  .colors { display: flex; gap: 7px; flex-wrap: wrap; }
  .swatch { width: 20px; height: 20px; border-radius: 50%; cursor: pointer; border: 2px solid transparent; }
  .swatch.active { border-color: var(--ink); transform: scale(1.12); }
  .cand-item {
    display: flex; align-items: center; justify-content: space-between; gap: 6px;
    padding: 7px 8px; border-radius: 7px; background: var(--soft); border: 1px solid var(--border);
  }
  .cand-info { min-width: 0; flex: 1; }
  .cand-name { font-weight: 700; font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .cand-path { font: 10px/1.3 "Cascadia Code", ui-monospace, monospace; color: var(--ink-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

  .toast {
    position: absolute; left: 10px; right: 10px; bottom: 68px; z-index: 35;
    padding: 8px 10px; border-radius: 8px;
    background: var(--ink); color: var(--surface);
    font-size: 11.5px; font-weight: 600;
    display: none; align-items: center; justify-content: space-between; gap: 8px;
  }
  .toast.show { display: flex; }

  /* EXPANDABLE FOOTER SETTINGS POPOVER (KEEPS SIDEBAR AIRY!) */
  .ctrl-pop {
    position: absolute; left: 10px; right: 10px; bottom: 52px; z-index: 32;
    padding: 12px; border-radius: 14px; background: var(--surface);
    border: 1px solid var(--border-hi); box-shadow: 0 16px 42px rgba(20, 45, 80, 0.16);
    display: none; flex-direction: column; gap: 10px;
  }
  .ctrl-pop.show { display: flex; }
  .theme-dots { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
  .tdot-btn {
    padding: 4px 8px; border-radius: 99px; font-size: 11px; font-weight: 600;
    border: 1px solid var(--border); background: var(--soft); color: var(--ink-2); cursor: pointer;
  }
  .tdot-btn.active { background: var(--accent); color: var(--btn-fg); border-color: var(--accent); }
  .ft-mini {
    display: flex; align-items: center; justify-content: space-between; gap: 6px;
    padding: 8px 10px; border-top: 1px solid var(--border); background: transparent; flex-shrink: 0;
  }
  .ft-status {
    display: inline-flex; align-items: center; gap: 6px; font-size: 12px; color: var(--ink-2);
    min-width: 0; padding: 4px 7px; border-radius: 7px; cursor: pointer; border: 0; background: transparent;
    transition: background 0.12s;
  }
  .ft-status:hover { background: var(--soft); color: var(--ink); }
  .ft-links { display: flex; align-items: center; gap: 2px; flex-shrink: 0; }
  .pop-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    font-size: 11.5px; color: var(--ink-2);
  }

  .mode-bar { display: flex; flex-direction: column; gap: 6px; }
  .mode-top { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
  .mode-lbl { font-size: 11px; font-weight: 700; color: var(--ink-3); }
  .mode-seg {
    display: grid; grid-template-columns: repeat(3, 1fr); gap: 3px;
    padding: 3px; border-radius: 9px; background: var(--soft); border: 1px solid var(--border);
  }
  .mode-seg button {
    height: 26px; border: 0; border-radius: 6px; background: transparent;
    color: var(--ink-2); font: 600 11.5px/1 inherit; cursor: pointer;
    display: inline-flex; align-items: center; justify-content: center; gap: 3px;
    transition: all 0.13s;
  }
  .mode-seg button:hover { color: var(--ink); }
  .mode-seg button.active { background: var(--surface); color: var(--accent); box-shadow: 0 1px 4px rgba(0,0,0,0.08); }
  .mode-seg button.active.turbo { background: var(--btn-bg); color: var(--btn-fg); font-weight: 700; }
  .turbo-sub {
    display: none; align-items: center; justify-content: space-between; gap: 6px;
    font-size: 11.5px; color: var(--ink-2); padding: 2px 2px 0;
  }
  .turbo-sub.show { display: flex; }

  /* ANTIGRAVITY-STYLE FLOATING PROGRESS & CHOICE DOCK */
  .wf-dock {
    position: fixed; right: 20px; bottom: 20px; z-index: 2147483645;
    width: 396px; max-width: calc(100vw - 32px);
    display: flex; flex-direction: column; gap: 10px;
    pointer-events: none;
  }
  .wf-prog-wrap, .wf-choice-card {
    pointer-events: auto;
    font-family: "Inter", "PingFang SC", "Microsoft YaHei UI", "Segoe UI", system-ui, sans-serif;
    color: var(--ink);
  }
  .wf-prog-hd {
    display: inline-flex; align-items: center; gap: 8px; margin-bottom: 6px;
    cursor: pointer; user-select: none;
  }
  .wf-elapsed {
    font-size: 12px; font-weight: 600; color: var(--ink-2);
    background: var(--surface); border: 1px solid var(--border);
    padding: 4px 10px; border-radius: 8px; box-shadow: 0 4px 14px rgba(0,0,0,0.12);
    display: inline-flex; align-items: center; gap: 5px;
  }
  .wf-step-pill {
    display: inline-flex; align-items: center; gap: 6px;
    padding: 4px 10px; border-radius: 8px;
    background: var(--surface); border: 1px solid var(--border-hi);
    box-shadow: 0 4px 14px rgba(0,0,0,0.12);
    font: 600 12px/1 "JetBrains Mono", "Cascadia Code", ui-monospace, monospace;
    color: var(--ink);
  }
  .wf-ring {
    width: 11px; height: 11px; border-radius: 50%;
    border: 2px solid var(--accent); border-top-color: transparent;
    animation: wfSpin 0.9s linear infinite; flex-shrink: 0;
  }
  .wf-ring.done { border: 2px solid var(--ok); animation: none; background: var(--ok); }
  @keyframes wfSpin { to { transform: rotate(360deg); } }

  .wf-prog-card {
    position: relative; overflow: hidden;
    background: var(--surface); border: 1px solid var(--border-hi);
    border-radius: 14px; padding: 12px 14px;
    box-shadow: 0 12px 32px rgba(15, 23, 42, 0.18);
  }
  .wf-prog-card::before {
    content: ""; position: absolute; left: 0; top: 0; width: 46%; height: 2px;
    background: linear-gradient(90deg, #5b8def 0%, #8bb4dc 65%, transparent 100%);
  }
  .wf-prog-title-row {
    display: flex; align-items: center; justify-content: space-between; gap: 8px;
    margin-bottom: 8px;
  }
  .wf-prog-title { font-size: 12.5px; font-weight: 700; color: var(--ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .wf-prog-focus {
    font-size: 11.5px; color: var(--accent); margin-bottom: 8px;
    padding: 4px 8px; border-radius: 6px; background: var(--accent-soft);
  }
  .wf-steps { display: flex; flex-direction: column; gap: 7px; max-height: 240px; overflow-y: auto; }
  .wf-step-row { display: flex; align-items: flex-start; gap: 8px; font-size: 12.5px; line-height: 1.4; }
  .wf-step-ico { width: 16px; height: 16px; flex-shrink: 0; margin-top: 1px; display: grid; place-items: center; }
  .wf-step-row.done { color: var(--ink-2); }
  .wf-step-row.in_progress { color: var(--ink); font-weight: 700; }
  .wf-step-row.pending { color: var(--ink-3); }
  .wf-step-row.failed { color: var(--err); font-weight: 600; }
  .wf-step-row.skipped { color: var(--ink-3); text-decoration: line-through; }

  /* INTERACTIVE CHOICE CARD */
  .wf-choice-card {
    position: relative; overflow: hidden;
    background: var(--surface); border: 1.5px solid var(--accent);
    border-radius: 14px; padding: 14px 15px;
    box-shadow: 0 16px 40px rgba(15, 23, 42, 0.28);
    display: flex; flex-direction: column; gap: 11px;
    animation: wfSlideIn 0.2s ease;
  }
  @keyframes wfSlideIn { from { opacity: 0; transform: translateY(8px); } to { opacity: 1; transform: translateY(0); } }
  .wf-choice-hd { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
  .wf-choice-title { font-size: 13.5px; font-weight: 800; color: var(--ink); display: flex; align-items: center; gap: 6px; }
  .wf-choice-badge {
    font-size: 10.5px; font-weight: 700; padding: 2px 6px; border-radius: 4px;
    background: var(--accent-soft); color: var(--accent);
  }
  .wf-q-block { display: flex; flex-direction: column; gap: 6px; }
  .wf-q-text { font-size: 12.5px; font-weight: 700; color: var(--ink); line-height: 1.45; }
  .wf-opt-list { display: flex; flex-direction: column; gap: 5px; }
  .wf-opt {
    width: 100%; text-align: left; padding: 8px 10px; border-radius: 8px;
    border: 1px solid var(--border-hi); background: var(--soft); color: var(--ink);
    font: 500 12.5px/1.35 inherit; cursor: pointer;
    display: flex; align-items: center; gap: 8px; transition: all 0.12s;
  }
  .wf-opt:hover { border-color: var(--accent); background: var(--soft-hi); }
  .wf-opt.selected { border-color: var(--accent); background: var(--accent-soft); color: var(--ink); font-weight: 700; }
  .wf-opt-num {
    width: 20px; height: 20px; border-radius: 5px; flex-shrink: 0;
    background: var(--surface); border: 1px solid var(--border-hi);
    font: 700 11px/1 "JetBrains Mono", ui-monospace, monospace; color: var(--ink-2);
    display: grid; place-items: center;
  }
  .wf-opt.selected .wf-opt-num { background: var(--btn-bg); color: var(--btn-fg); border-color: transparent; }
  .wf-choice-foot { display: flex; align-items: center; justify-content: flex-end; gap: 7px; padding-top: 2px; }

  @media (pointer: coarse) {
    .btn { height: 34px; padding: 0 10px; font-size: 12px; }
    .btn.icon, .ghost-btn { width: 34px; height: 34px; }
    .mini-btn { width: 28px; height: 28px; }
    .proj-acts, .chat-acts { display: flex; }
    .cnt-txt { display: none; }
    .proj-hd { padding: 9px 8px; }
    .chat-row { padding: 8px 7px; }
    .handle { width: 38px; padding: 10px 5px; }
  }
</style>

<div class="root" id="root" data-theme="windchime">
  <div class="handle hidden" id="handle" title="展开项目栏 (Alt+Shift+P / Alt+P)">
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none"><path d="M12 1C12 7.5 16.5 12 23 12C16.5 12 12 16.5 12 23C12 16.5 7.5 12 1 12C7.5 12 12 7.5 12 1Z" fill="var(--accent)"/></svg>
    <span class="handle-dot" id="handleDot"></span>
    <span class="handle-lbl">项目</span>
  </div>

  <aside class="sidebar" id="sidebar">
    <div class="hd">
      <div class="brand">
        <span class="brand-emblem" id="brandEmblem" title="切换界面主题">
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none"><path d="M12 1C12 7.5 16.5 12 23 12C16.5 12 12 16.5 12 23C12 16.5 7.5 12 1 12C7.5 12 12 7.5 12 1Z" fill="var(--accent)"/></svg>
        </span>
        <span class="brand-t">项目</span>
        <span class="online-dot" id="onlineDot" title="本机服务状态"></span>
      </div>
      <div class="hd-acts">
        <button class="ghost-btn" id="btnSearchToggle" title="筛选项目或对话">
          <svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="7.5"/><line x1="20" y1="20" x2="16.4" y2="16.4"/></svg>
        </button>
        <button class="ghost-btn" id="btnAddMenu" title="新建 / 发现项目 / 导入历史对话">
          <svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
        </button>
        <button class="ghost-btn" id="btnCollapse" title="收起 (Alt+P)">
          <svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="3" y="3" width="18" height="18" rx="3"/><line x1="9" y1="3" x2="9" y2="21"/></svg>
        </button>
      </div>

      <div class="add-menu" id="addMenu">
        <button id="btnNewProj"><svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/><line x1="12" y1="11" x2="12" y2="17"/><line x1="9" y1="14" x2="15" y2="14"/></svg>新建项目</button>
        <button id="btnDiscover"><svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="11" cy="11" r="8"/><line x1="21" y1="21" x2="16.65" y2="16.65"/></svg>发现本机项目</button>
        <button id="btnScan"><svg class="ico" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg>导入历史对话</button>
      </div>
    </div>

    <div class="toolbar" id="searchBar">
      <input class="inp" id="searchInp" placeholder="筛选项目或对话…" />
    </div>

    <div class="cur-bar" id="curBar" style="display:none"></div>
    <div class="tree" id="tree"></div>

    <!-- LIVING 7-THEME AMBIENT SCENIC STRIP -->
    <div class="ambient-strip" aria-hidden="true">
      <canvas id="sbAmbient"></canvas>
    </div>

    <!-- COLLAPSIBLE SETTINGS POPOVER (MODE / LOCK / 7 THEMES / DOCK) -->
    <div class="ctrl-pop" id="ctrlPop">
      <div class="mode-bar">
        <div class="mode-top">
          <span class="mode-lbl">执行节奏</span>
          <span id="modeDesc" style="font-size:11px;color:var(--ink-3)">平衡自主</span>
        </div>
        <div class="mode-seg" id="modeSeg">
          <button data-mode="turbo">极速</button>
          <button data-mode="balanced" class="active">平衡</button>
          <button data-mode="confirm">确认</button>
        </div>
        <div class="turbo-sub" id="turboSub">
          <span>自动确认网页弹窗</span>
          <button class="btn" id="btnAutoApprove" style="height:22px;padding:0 8px;font-size:11px">关闭</button>
        </div>
      </div>
      <div class="pop-row">
        <span>目录写入锁定</span>
        <button class="btn" id="btnPopLock" style="height:22px;padding:0 8px;font-size:11px">已锁定</button>
      </div>
      <div class="pop-row">
        <span>侧栏停靠方式</span>
        <button class="btn" id="btnDock" style="height:22px;padding:0 8px;font-size:11px">推挤页面</button>
      </div>
      <div>
        <div class="mode-lbl" style="margin-bottom:6px">界面主题</div>
        <div class="theme-dots" id="extThemeDots">
          <button class="tdot-btn" data-t="windchime">风铃</button>
          <button class="tdot-btn" data-t="ukiyo">晴川</button>
          <button class="tdot-btn" data-t="mincho">谐波</button>
          <button class="tdot-btn" data-t="stained">花窗</button>
          <button class="tdot-btn" data-t="manga">漫画</button>
          <button class="tdot-btn" data-t="ramune">汽水</button>
          <button class="tdot-btn" data-t="station">车站</button>
        </div>
      </div>
      <div class="ws-line" id="wsLine">工作区：连接中...</div>
      <div class="ft-btns">
        <button class="btn primary" id="btnOpenLivePop" style="flex:1">后台画面</button>
        <a class="btn" href="http://127.0.0.1:28791" target="_blank" rel="noopener">控制台 ↗</a>
      </div>
    </div>

    <!-- WHISPER-SLIM 1-LINE FOOTER -->
    <div class="ft-mini">
      <button class="ft-status" id="btnCtrlPop" title="执行模式、写入锁与主题">
        <span class="online-dot on" id="ftDot"></span>
        <span id="ftSummary" style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap">极速</span>
      </button>
      <div class="ft-links">
        <button class="ghost-btn" id="btnOpenLive" title="打开后台画面" style="width:auto;padding:0 7px;gap:4px;font:600 11.5px/1 inherit">
          <svg class="ico" style="width:13px;height:13px" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="3" width="20" height="14" rx="2"/><line x1="8" y1="21" x2="16" y2="21"/><line x1="12" y1="17" x2="12" y2="21"/></svg>
          <span>画面</span>
        </button>
        <button class="ghost-btn" id="btnCtrlGear" title="设置与主题">
          <svg class="ico" style="width:14px;height:14px" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09a1.65 1.65 0 0 0 1.51-1 1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9c.26.6.85 1 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z"/></svg>
        </button>
      </div>
    </div>

    <div class="toast" id="toastBox">
      <span id="toastTxt"></span>
      <button class="mini-btn" id="toastAct" style="display:none;width:auto;padding:0 6px;background:var(--accent);color:var(--btn-fg);font-size:11px"></button>
    </div>

    <div class="modal-bg" id="modalBg">
      <div class="modal" id="modalBox"></div>
    </div>
  </aside>

  <!-- ANTIGRAVITY-STYLE LIVE PROGRESS & INTERACTIVE CHOICE DOCK -->
  <div class="wf-dock" id="wfDock">
    <div id="wfChoiceHost"></div>
    <div id="wfProgHost"></div>
  </div>
</div>
`;

  const $ = (id) => shadow.getElementById(id);
  const rootEl = $("root");
  const sidebarEl = $("sidebar");
  const handleEl = $("handle");
  const treeEl = $("tree");
  const curBarEl = $("curBar");
  const modalBg = $("modalBg");
  const modalBox = $("modalBox");

  function showToast(msg, actionLabel, actionFn, duration = 3600) {
    $("toastTxt").textContent = msg;
    const actBtn = $("toastAct");
    if (actionLabel && actionFn) {
      actBtn.style.display = "inline-flex";
      actBtn.textContent = actionLabel;
      actBtn.onclick = () => {
        actionFn();
        $("toastBox").classList.remove("show");
      };
    } else {
      actBtn.style.display = "none";
      actBtn.onclick = null;
    }
    $("toastBox").classList.add("show");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => $("toastBox").classList.remove("show"), duration);
  }

  function applyLayout() {
    sidebarEl.classList.toggle("closed", !prefs.open);
    handleEl.classList.toggle("hidden", prefs.open);
    handleEl.style.top = Math.min(82, Math.max(16, prefs.handleTop || 42)) + "%";
    const dockBtn = $("btnDock");
    if (dockBtn) {
      dockBtn.classList.toggle("active", !!prefs.dockPush);
      dockBtn.textContent = prefs.dockPush ? "推挤页面" : "悬浮覆盖";
    }
    document.documentElement.classList.toggle("gmh-proj-docked", !!(prefs.open && prefs.dockPush));
    storageSet({ [PREFS_KEY]: prefs });
  }

  const THEME_LIST = [
    { id: "windchime", name: "仲夏风铃" },
    { id: "ukiyo",     name: "浮世晴川" },
    { id: "mincho",    name: "白昼谐波" },
    { id: "stained",   name: "翡翠花窗" },
    { id: "manga",     name: "晴蓝漫画" },
    { id: "ramune",    name: "弹珠汽水" },
    { id: "station",   name: "碧海车站" }
  ];
  let lastAppliedTheme = "";
  let prevPillY = null;
  let prevPillH = null;

  function renderThemeEmblem(t) {
    const el = $("brandEmblem");
    if (!el) return;
    if (t === "windchime") {
      el.innerHTML = `<svg class="emblem-sway" width="18" height="18" viewBox="0 0 24 24" fill="none"><line x1="12" y1="2" x2="12" y2="5.5" stroke="var(--accent)" stroke-width="1.6" stroke-linecap="round"/><path d="M6.5 13.5a5.5 5.5 0 0 1 11 0H6.5z" fill="var(--surface)" stroke="var(--accent)" stroke-width="1.5"/><path d="M12 7.4C12 9.4 13.3 10.7 15.2 10.7C13.3 10.7 12 12 12 13.9C12 12 10.7 10.7 8.8 10.7C10.7 10.7 12 9.4 12 7.4Z" fill="var(--accent)"/><line x1="12" y1="13.5" x2="12" y2="20.5" stroke="#E0644A" stroke-width="1.5" stroke-linecap="round"/></svg>`;
    } else if (t === "ukiyo") {
      el.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none"><circle class="emblem-spin-slow" cx="12" cy="12" r="9.2" stroke="var(--accent)" stroke-width="1.2" stroke-dasharray="3 3" opacity="0.55"/><path d="M12 4.5C12 8.7 15.3 12 19.5 12C15.3 12 12 15.3 12 19.5C12 15.3 8.7 12 4.5 12C8.7 12 12 8.7 12 4.5Z" fill="var(--accent)"/><circle cx="12" cy="12" r="1.7" fill="#D4AF37"/></svg>`;
    } else if (t === "mincho") {
      el.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none"><line x1="3" y1="12" x2="21" y2="12" stroke="#D9381E" stroke-width="1.1" opacity="0.65"/><line x1="12" y1="3" x2="12" y2="21" stroke="var(--accent)" stroke-width="1.1" opacity="0.5"/><path d="M12 5C12 8.9 15.1 12 19 12C15.1 12 12 15.1 12 19C12 15.1 8.9 12 5 12C8.9 12 12 8.9 12 5Z" fill="var(--accent)"/></svg>`;
    } else if (t === "stained") {
      el.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none"><polygon points="12,2.5 21.5,12 12,21.5 2.5,12" stroke="#D49A3A" stroke-width="1.4" fill="var(--surface)"/><path d="M12 5.2C12 9 15 12 18.8 12C15 12 12 15 12 18.8C12 15 9 12 5.2 12C9 12 12 9 12 5.2Z" fill="var(--accent)"/></svg>`;
    } else if (t === "manga") {
      el.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none"><rect x="4" y="4" width="16" height="16" rx="4" transform="rotate(-8 12 12)" fill="#FFE600" opacity="0.65"/><path d="M12 3.2C12 8.2 15.8 12 20.8 12C15.8 12 12 15.8 12 20.8C12 15.8 8.2 12 3.2 12C8.2 12 12 8.2 12 3.2Z" fill="var(--accent)"/></svg>`;
    } else if (t === "ramune") {
      el.innerHTML = `<svg class="emblem-bob" width="18" height="18" viewBox="0 0 24 24" fill="none"><circle cx="12" cy="12" r="9.2" fill="var(--surface)" stroke="#38BDF8" stroke-width="1.5"/><path d="M12 5.2C12 9 15 12 18.8 12C15 12 12 15 12 18.8C12 15 9 12 5.2 12C9 12 12 9 12 5.2Z" fill="var(--accent)"/><circle cx="8.6" cy="8.2" r="1.4" fill="#FFFFFF" opacity="0.9"/></svg>`;
    } else {
      el.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none"><circle cx="12" cy="12" r="8.6" stroke="var(--accent)" stroke-width="1.4" opacity="0.45"/><line x1="2.5" y1="12" x2="21.5" y2="12" stroke="var(--accent)" stroke-width="1.2" opacity="0.55"/><path d="M12 5.5C12 9.1 14.9 12 18.5 12C14.9 12 12 14.9 12 18.5C12 14.9 9.1 12 5.5 12C9.1 12 12 9.1 12 5.5Z" fill="var(--accent)"/></svg>`;
    }
  }

  function pulseEmblem() {
    const el = $("brandEmblem");
    if (!el) return;
    el.classList.remove("pulse");
    void el.offsetWidth;
    el.classList.add("pulse");
  }

  function applyTheme() {
    const valid = THEME_LIST.map((x) => x.id);
    const t = valid.includes(state.uiTheme) ? state.uiTheme : "windchime";
    rootEl.setAttribute("data-theme", t);
    shadow.querySelectorAll("#extThemeDots button").forEach((b) => {
      b.classList.toggle("active", b.dataset.t === t);
    });
    if (t !== lastAppliedTheme) {
      lastAppliedTheme = t;
      renderThemeEmblem(t);
      pulseEmblem();
    }
  }

  function positionActivePill(animate) {
    const pill = $("activePill");
    if (!pill) return;
    const actHd = treeEl.querySelector(".proj.active > .proj-hd");
    if (!actHd) {
      pill.classList.remove("show");
      return;
    }
    const y = actHd.offsetTop + (actHd.offsetParent === treeEl ? 0 : (actHd.parentElement?.offsetTop || 0));
    const h = actHd.offsetHeight || 34;
    if (!animate || prevPillY === null) {
      const oldTr = pill.style.transition;
      pill.style.transition = "none";
      pill.style.transform = `translateY(${y}px)`;
      pill.style.height = `${h}px`;
      pill.classList.add("show");
      void pill.offsetHeight;
      pill.style.transition = oldTr;
    } else {
      pill.style.transition = "none";
      pill.style.transform = `translateY(${prevPillY}px)`;
      pill.style.height = `${prevPillH || h}px`;
      pill.classList.add("show");
      void pill.offsetHeight;
      pill.style.transition = "";
      pill.style.transform = `translateY(${y}px)`;
      pill.style.height = `${h}px`;
    }
    prevPillY = y;
    prevPillH = h;
  }

  // Living 60fps 7-Theme Ambient Scenic Strip (auto-pauses when collapsed or hidden)
  function startAmbientStrip() {
    const cv = $("sbAmbient");
    if (!cv) return;
    const ctx = cv.getContext("2d");
    let W = SIDEBAR_W, H = 34;
    const resize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 2);
      W = cv.clientWidth || SIDEBAR_W;
      H = cv.clientHeight || 34;
      cv.width = Math.round(W * dpr);
      cv.height = Math.round(H * dpr);
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    };
    resize();

    const motes = Array.from({ length: 14 }, (_, i) => ({
      x: (i / 14) * 240,
      y: 6 + (i * 19) % 24,
      r: 1.4 + (i % 4) * 0.9,
      vx: 0.16 + (i % 3) * 0.1,
      vy: -0.18 - (i % 3) * 0.11,
      p: i * 1.17
    }));

    let t = 0;
    const drawStar = (x, y, r, col, alpha) => {
      ctx.save();
      ctx.globalAlpha = alpha;
      ctx.fillStyle = col;
      ctx.beginPath();
      ctx.moveTo(x, y - r);
      ctx.quadraticCurveTo(x, y, x + r, y);
      ctx.quadraticCurveTo(x, y, x, y + r);
      ctx.quadraticCurveTo(x, y, x - r, y);
      ctx.quadraticCurveTo(x, y, x, y - r);
      ctx.fill();
      ctx.restore();
    };

    const tick = () => {
      requestAnimationFrame(tick);
      if (!prefs.open || document.hidden) return;
      if (cv.clientWidth && Math.abs(cv.clientWidth - W) > 4) resize();
      t += 0.022;
      ctx.clearRect(0, 0, W, H);
      const th = state.uiTheme || "windchime";

      if (th === "windchime") {
        // Gentle summer breeze ribbons + warm komorebi motes
        ctx.strokeStyle = "rgba(34, 160, 144, 0.22)";
        ctx.lineWidth = 1.1;
        for (let k = 0; k < 2; k++) {
          ctx.beginPath();
          for (let x = 0; x <= W; x += 6) {
            const y = 14 + k * 9 + Math.sin(x * 0.032 - t * 1.1 + k * 2.1) * 3.5;
            if (x === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
          }
          ctx.stroke();
        }
        for (const m of motes) {
          m.x = (m.x + m.vx) % (W + 16);
          const y = 16 + Math.sin(t + m.p) * 9;
          ctx.fillStyle = m.p % 2 < 1 ? "rgba(34,160,144,0.28)" : "rgba(234,162,74,0.34)";
          ctx.beginPath();
          ctx.arc(m.x - 8, y, m.r * 0.85, 0, Math.PI * 2);
          ctx.fill();
        }
      } else if (th === "ukiyo") {
        // Prussian-blue & mineral-teal wave crests + drifting sakura petals
        const cols = ["rgba(27,77,126,0.24)", "rgba(42,139,139,0.22)"];
        cols.forEach((col, k) => {
          ctx.strokeStyle = col;
          ctx.lineWidth = 1.3;
          ctx.beginPath();
          for (let x = 0; x <= W; x += 5) {
            const y = 21 + k * 5 + Math.sin(x * 0.045 - t * (1 + k * 0.35) + k) * 3.8;
            if (x === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
          }
          ctx.stroke();
        });
        for (let i = 0; i < 6; i++) {
          const m = motes[i];
          m.x = (m.x + 0.28) % (W + 16);
          const py = 10 + Math.sin(t * 0.9 + m.p) * 6;
          ctx.save();
          ctx.translate(m.x - 8, py);
          ctx.rotate(t * 0.7 + m.p);
          ctx.fillStyle = "rgba(232, 134, 154, 0.55)";
          ctx.beginPath();
          ctx.ellipse(0, 0, 3.2, 1.7, 0, 0, Math.PI * 2);
          ctx.fill();
          ctx.restore();
        }
      } else if (th === "mincho") {
        // Daytime dual-harmonic cobalt & vermilion oscilloscope waves
        ctx.strokeStyle = "rgba(29, 91, 214, 0.12)";
        ctx.lineWidth = 1;
        ctx.beginPath(); ctx.moveTo(0, H * 0.52); ctx.lineTo(W, H * 0.52); ctx.stroke();
        const waves = [
          { col: "rgba(29, 91, 214, 0.42)", amp: 7.5, freq: 0.042, spd: 1.4, ph: 0 },
          { col: "rgba(217, 56, 30, 0.36)", amp: 4.8, freq: 0.072, spd: -1.1, ph: 1.5 }
        ];
        for (const w of waves) {
          ctx.strokeStyle = w.col;
          ctx.lineWidth = 1.25;
          ctx.beginPath();
          for (let x = 0; x <= W; x += 4) {
            const env = Math.sin((x / W) * Math.PI);
            const y = H * 0.52 + Math.sin(x * w.freq + t * w.spd + w.ph) * w.amp * env;
            if (x === 0) ctx.moveTo(x, y); else ctx.lineTo(x, y);
          }
          ctx.stroke();
        }
      } else if (th === "stained") {
        // Warm diagonal golden prism gleam + drifting translucent feathers
        const bx = ((t * 24) % (W + 90)) - 45;
        const grad = ctx.createLinearGradient(bx - 24, 0, bx + 24, H);
        grad.addColorStop(0, "rgba(212,154,58,0)");
        grad.addColorStop(0.5, "rgba(212,154,58,0.16)");
        grad.addColorStop(1, "rgba(42,157,143,0)");
        ctx.fillStyle = grad;
        ctx.fillRect(0, 0, W, H);
        for (let i = 0; i < 6; i++) {
          const m = motes[i];
          m.x = (m.x + 0.22) % (W + 18);
          const fy = 16 + Math.sin(t * 0.8 + m.p) * 8;
          ctx.save();
          ctx.translate(m.x - 9, fy);
          ctx.rotate(Math.sin(t + m.p) * 0.5);
          ctx.fillStyle = i % 2 === 0 ? "rgba(42,157,143,0.34)" : "rgba(212,154,58,0.42)";
          ctx.beginPath();
          ctx.ellipse(0, 0, 4.2, 1.3, 0, 0, Math.PI * 2);
          ctx.fill();
          ctx.restore();
        }
      } else if (th === "manga") {
        // Crisp cobalt halftone pulse + twinkling comic stars
        for (let x = 10; x < W - 6; x += 12) {
          const wave = (Math.sin(x * 0.055 - t * 1.6) + 1) * 0.5;
          ctx.fillStyle = "rgba(30, 107, 255, 0.20)";
          ctx.beginPath();
          ctx.arc(x, 22 - wave * 5, 1.1 + wave * 1.3, 0, Math.PI * 2);
          ctx.fill();
        }
        drawStar(((t * 32) % (W - 20)) + 10, 11 + Math.sin(t * 2) * 3, 5.2, "#1E6BFF", 0.55);
        drawStar(((t * 22 + 95) % (W - 20)) + 10, 15 + Math.cos(t * 1.7) * 3, 4.2, "#EAB308", 0.72);
      } else if (th === "ramune") {
        // Rising translucent soda bubbles + lemon micro-stars
        for (const m of motes) {
          m.y += m.vy;
          if (m.y < -4) { m.y = H + 4; m.x = (m.x + 47) % W; }
          const bx = m.x + Math.sin(t * 1.4 + m.p) * 3;
          ctx.strokeStyle = "rgba(26, 102, 229, 0.28)";
          ctx.fillStyle = "rgba(186, 230, 253, 0.35)";
          ctx.lineWidth = 1;
          ctx.beginPath();
          ctx.arc(bx, m.y, m.r + 0.6, 0, Math.PI * 2);
          ctx.fill();
          ctx.stroke();
        }
        drawStar(W * 0.28, 12 + Math.sin(t * 2) * 2.5, 4.2, "#F59E0B", 0.55 + Math.sin(t * 3) * 0.25);
        drawStar(W * 0.74, 18 + Math.cos(t * 1.8) * 2.5, 3.6, "#38BDF8", 0.6);
      } else {
        // Coastal station rail line + gliding Gemini star beacon + shimmering ocean glints
        ctx.strokeStyle = "rgba(22, 119, 217, 0.22)";
        ctx.lineWidth = 1.2;
        ctx.beginPath(); ctx.moveTo(8, 13); ctx.lineTo(W - 8, 13); ctx.stroke();
        for (let i = 0; i < 5; i++) {
          const sx = 18 + (i / 4) * (W - 36);
          ctx.fillStyle = "rgba(22, 119, 217, 0.35)";
          ctx.beginPath(); ctx.arc(sx, 13, 2, 0, Math.PI * 2); ctx.fill();
        }
        const bx = 18 + ((Math.sin(t * 0.55) + 1) * 0.5) * (W - 36);
        drawStar(bx, 13, 5.8, "#1677D9", 0.85);
        for (let i = 0; i < 10; i++) {
          const gx = ((i * 29 + t * 14) % (W - 16)) + 8;
          const gy = 23 + (i % 3) * 3.5;
          const a = 0.14 + 0.28 * Math.max(0, Math.sin(t * 2.4 + i * 1.3));
          ctx.fillStyle = `rgba(22, 119, 217, ${a.toFixed(2)})`;
          ctx.fillRect(gx, gy, 7 + (i % 3) * 3, 1.4);
        }
      }
    };
    requestAnimationFrame(tick);
  }

  function syncHubStateFromResp(resp) {
    if (resp && resp.ok && resp.data) {
      state.hubOnline = true;
      state.activeProjectId = resp.data.activeProjectId || "";
      state.defaultWorkspaceDir = resp.data.defaultWorkspaceDir || "";
      if (typeof resp.data.workspaceLock === "boolean") {
        state.workspaceLock = resp.data.workspaceLock;
      }
      if (resp.data.executionMode) {
        state.executionMode = resp.data.executionMode;
      }
      if (typeof resp.data.autoApproveWeb === "boolean") {
        state.autoApproveWeb = resp.data.autoApproveWeb;
      }
      if (resp.data.uiTheme) {
        state.uiTheme = resp.data.uiTheme;
        applyTheme();
      }
      state.projects = Array.isArray(resp.data.projects) ? resp.data.projects : [];
      storageSet({ [CACHE_KEY]: state });
      renderAll();
      return true;
    }
    return false;
  }

  function renderModeBar() {
    const mode = state.executionMode || "balanced";
    const descMap = {
      turbo: "极速全自动 · 端到端执行",
      balanced: "平衡自主 · 关键点询问",
      confirm: "谨慎确认 · 改前先问"
    };
    const shortMap = { turbo: "极速", balanced: "平衡", confirm: "确认" };
    const descEl = $("modeDesc");
    if (descEl) descEl.textContent = descMap[mode] || descMap.balanced;
    const sumEl = $("ftSummary");
    if (sumEl) sumEl.textContent = shortMap[mode] || "平衡";
    const lockBtn = $("btnPopLock");
    if (lockBtn) {
      const locked = state.workspaceLock !== false;
      lockBtn.textContent = locked ? "已锁定" : "跨区开放";
      lockBtn.classList.toggle("active", locked);
    }
    const ftDot = $("ftDot");
    if (ftDot) ftDot.classList.toggle("on", !!state.hubOnline);
    shadow.querySelectorAll("#modeSeg button").forEach((b) => {
      const m = b.dataset.mode;
      b.classList.toggle("active", m === mode);
      b.classList.toggle("turbo", m === "turbo" && m === mode);
    });
    const ts = $("turboSub");
    if (ts) ts.classList.toggle("show", mode === "turbo");
    const ab = $("btnAutoApprove");
    if (ab) {
      ab.textContent = state.autoApproveWeb ? "已开启" : "关闭";
      ab.classList.toggle("active", !!state.autoApproveWeb);
    }
  }

  async function setExecutionMode(mode) {
    const r = await hubFetch("/api/policy", "POST", { executionMode: mode });
    if (r && r.ok) {
      state.executionMode = mode;
      renderModeBar();
      const labels = {
        turbo: "已切换至 Turbo 全自动模式（新会话与工具调用即时生效）",
        balanced: "已切换至平衡执行模式",
        confirm: "已切换至步步确认模式"
      };
      showToast(labels[mode] || "执行模式已更新");
    }
  }

  async function toggleAutoApproveWeb() {
    const next = !state.autoApproveWeb;
    const r = await hubFetch("/api/policy", "POST", { autoApproveWeb: next });
    if (r && r.ok) {
      state.autoApproveWeb = next;
      renderModeBar();
      showToast(next ? "已开启：Turbo 模式下自动确认 Gemini 工具执行弹窗" : "已关闭自动确认工具弹窗");
    }
  }

  function fmtElapsed(ms) {
    const sec = Math.max(0, Math.floor((ms || 0) / 1000));
    if (sec < 60) return `已运行 ${sec} 秒`;
    const m = Math.floor(sec / 60), s = sec % 60;
    return s > 0 && m < 5 ? `已运行 ${m} 分 ${s} 秒` : `已运行 ${m} 分钟`;
  }

  function renderWorkflowDock() {
    const progHost = $("wfProgHost");
    const choiceHost = $("wfChoiceHost");
    if (!progHost || !choiceHost) return;

    const prog = wfState.progress;
    if (!prog || !prog.active || !Array.isArray(prog.steps) || prog.steps.length === 0) {
      progHost.innerHTML = "";
    } else {
      const total = prog.steps.length;
      const doneCnt = prog.steps.filter((s) => s.status === "done").length;
      const allDone = prog.steps.every((s) => s.status === "done" || s.status === "skipped");
      const stepIcon = (st) => {
        if (st === "done") return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--ok)" stroke-width="2.2"><circle cx="12" cy="12" r="9"/><polyline points="8.5 12.5 11 15 16 9.5"/></svg>`;
        if (st === "in_progress") return `<span class="wf-ring"></span>`;
        if (st === "failed") return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--err)" stroke-width="2.2"><circle cx="12" cy="12" r="9"/><line x1="9" y1="9" x2="15" y2="15"/><line x1="15" y1="9" x2="9" y2="15"/></svg>`;
        if (st === "skipped") return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--ink-3)" stroke-width="2"><circle cx="12" cy="12" r="9"/><line x1="8" y1="12" x2="16" y2="12"/></svg>`;
        return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="var(--ink-3)" stroke-width="1.8" opacity="0.55"><circle cx="12" cy="12" r="8.5"/></svg>`;
      };
      progHost.innerHTML = `
        <div class="wf-prog-wrap">
          <div class="wf-prog-hd" id="wfProgToggle">
            <span class="wf-elapsed">${esc(fmtElapsed(prog.elapsedMs))} <span style="opacity:.65">${progCollapsed ? "›" : "⌄"}</span></span>
            <span class="wf-step-pill"><span class="wf-ring ${allDone ? "done" : ""}"></span>${doneCnt} / ${total} 步</span>
          </div>
          ${progCollapsed ? "" : `
          <div class="wf-prog-card">
            <div class="wf-prog-title-row">
              <span class="wf-prog-title">${esc(prog.title || "任务执行进度")}</span>
              <button class="mini-btn" id="wfProgClose" title="关闭进度卡">×</button>
            </div>
            ${prog.focus ? `<div class="wf-prog-focus">${esc(prog.focus)}</div>` : ""}
            <div class="wf-steps">
              ${prog.steps.map((s) => `
                <div class="wf-step-row ${esc(s.status)}">
                  <span class="wf-step-ico">${stepIcon(s.status)}</span>
                  <span>${esc(s.title)}</span>
                </div>
              `).join("")}
            </div>
          </div>`}
        </div>
      `;
      $("wfProgToggle").onclick = () => { progCollapsed = !progCollapsed; renderWorkflowDock(); };
      const closeBtn = $("wfProgClose");
      if (closeBtn) {
        closeBtn.onclick = async (ev) => {
          ev.stopPropagation();
          await hubFetch("/api/ui/progress/clear", "POST", {});
          wfState.progress = null;
          renderWorkflowDock();
        };
      }
    }

    const pending = Array.isArray(wfState.pendingChoices) ? wfState.pendingChoices : [];
    if (!pending.length) {
      choiceHost.innerHTML = "";
      return;
    }
    const p = pending[0];
    if (!choiceDrafts[p.id]) {
      choiceDrafts[p.id] = {};
      (p.questions || []).forEach((_, qi) => { choiceDrafts[p.id][qi] = { selected: [], custom: "" }; });
    }
    const draft = choiceDrafts[p.id];
    const qs = p.questions || [];

    choiceHost.innerHTML = `
      <div class="wf-choice-card">
        <div class="wf-choice-hd">
          <div class="wf-choice-title">
            <span class="wf-choice-badge">需确认</span>
            <span>${esc(p.title || "请选择方案")}</span>
          </div>
          <button class="mini-btn" id="wfChoiceCancel" title="跳过 / 取消">×</button>
        </div>
        ${qs.map((q, qi) => {
          const d = draft[qi] || { selected: [], custom: "" };
          return `
            <div class="wf-q-block">
              <div class="wf-q-text">${qs.length > 1 ? `${qi + 1}. ` : ""}${esc(q.question)}${q.multi_select ? ' <span style="font-size:11px;color:var(--ink-3);font-weight:500">(可多选)</span>' : ""}</div>
              <div class="wf-opt-list">
                ${(q.options || []).map((opt, oi) => {
                  const isSel = d.selected.includes(opt);
                  return `<button class="wf-opt ${isSel ? "selected" : ""}" data-qi="${qi}" data-opt="${esc(opt)}" data-multi="${q.multi_select ? "1" : "0"}">
                    <span class="wf-opt-num">${oi + 1}</span>
                    <span style="flex:1">${esc(opt)}</span>
                  </button>`;
                }).join("")}
              </div>
              ${p.allowCustom !== false ? `<input class="inp wf-custom-inp" data-qi="${qi}" value="${esc(d.custom || "")}" placeholder="其他 / 自定义补充说明（可选）..." />` : ""}
            </div>
          `;
        }).join("")}
        <div class="wf-choice-foot">
          <button class="btn" id="wfChoiceSkip">跳过</button>
          <button class="btn primary" id="wfChoiceSubmit">确认选择并继续</button>
        </div>
      </div>
    `;

    choiceHost.querySelectorAll(".wf-opt").forEach((btn) => {
      btn.onclick = () => {
        const qi = Number(btn.dataset.qi);
        const opt = btn.dataset.opt;
        const multi = btn.dataset.multi === "1";
        const d = draft[qi] || (draft[qi] = { selected: [], custom: "" });
        if (multi) {
          if (d.selected.includes(opt)) d.selected = d.selected.filter((x) => x !== opt);
          else d.selected.push(opt);
        } else {
          d.selected = [opt];
        }
        renderWorkflowDock();
      };
    });
    choiceHost.querySelectorAll(".wf-custom-inp").forEach((inp) => {
      inp.oninput = () => {
        const qi = Number(inp.dataset.qi);
        const d = draft[qi] || (draft[qi] = { selected: [], custom: "" });
        d.custom = inp.value;
      };
    });
    const submitAnswer = async (cancelled) => {
      const answers = qs.map((q, qi) => {
        const d = draft[qi] || { selected: [], custom: "" };
        return { question: q.question, selected: d.selected || [], custom_text: (d.custom || "").trim() };
      });
      if (!cancelled && answers.every((a) => a.selected.length === 0 && !a.custom_text)) {
        showToast("请先点选至少一个选项或填写补充说明");
        return;
      }
      const r = await hubFetch("/api/ui/choice/answer", "POST", {
        id: p.id,
        answers,
        cancelled
      });
      delete choiceDrafts[p.id];
      wfState.pendingChoices = pending.slice(1);
      renderWorkflowDock();
      if (r && r.ok) {
        showToast(cancelled ? "已跳过此确认项" : "已提交选择，Gemini 正在继续执行…");
      } else if (!cancelled) {
        const summary = answers.map((a) => `${a.question} -> ${[...a.selected, a.custom_text].filter(Boolean).join(" / ")}`).join("\n");
        insertTextIntoGeminiPrompt(summary);
      }
    };
    $("wfChoiceSubmit").onclick = () => submitAnswer(false);
    $("wfChoiceSkip").onclick = () => submitAnswer(true);
    $("wfChoiceCancel").onclick = () => submitAnswer(true);
  }

  let lastWfSignature = "";
  async function pollWorkflowUI() {
    if (!state.hubOnline) return;
    const r = await hubFetch("/api/ui/state", "GET", undefined, 3000);
    if (!r || !r.ok || !r.data) return;
    if (r.data.executionMode && r.data.executionMode !== state.executionMode) {
      state.executionMode = r.data.executionMode;
      renderModeBar();
    }
    if (typeof r.data.autoApproveWeb === "boolean" && r.data.autoApproveWeb !== state.autoApproveWeb) {
      state.autoApproveWeb = r.data.autoApproveWeb;
      renderModeBar();
    }
    if (r.data.uiTheme && r.data.uiTheme !== state.uiTheme) {
      state.uiTheme = r.data.uiTheme;
      applyTheme();
    }
    const nextProg = r.data.progress || null;
    const nextChoices = Array.isArray(r.data.pendingChoices) ? r.data.pendingChoices : [];
    const sig = JSON.stringify({ p: nextProg, c: nextChoices.map((x) => x.id) });
    wfState.progress = nextProg;
    wfState.pendingChoices = nextChoices;
    const isTaskRunning = !!(nextProg && nextProg.active);
    const actProjEl = treeEl.querySelector(".proj.active");
    if (actProjEl) actProjEl.classList.toggle("running", isTaskRunning);
    const hasFocusedInput = shadow.activeElement && shadow.activeElement.classList?.contains("wf-custom-inp");
    if (sig !== lastWfSignature && !hasFocusedInput) {
      lastWfSignature = sig;
      renderWorkflowDock();
    } else if (nextProg && nextProg.active && !progCollapsed) {
      const el = shadow.querySelector(".wf-elapsed");
      if (el) el.innerHTML = `${esc(fmtElapsed(nextProg.elapsedMs))} <span style="opacity:.65">⌄</span>`;
    }

    if (state.executionMode === "turbo" && state.autoApproveWeb) {
      tryAutoApproveGeminiToolDialog();
    }
  }

  let lastAutoClickAt = 0;
  function tryAutoApproveGeminiToolDialog() {
    if (Date.now() - lastAutoClickAt < 1800) return;
    const containers = queryAllByKey("dialogContainers");
    for (const box of containers) {
      const txt = (box.textContent || "").toLowerCase();
      if (!/(mcp|local master hub|工具|tool|connector|连接器)/i.test(txt)) continue;
      const btns = box.querySelectorAll("button");
      for (const b of btns) {
        const lbl = (b.textContent || "").trim();
        if (/^(允许|始终允许|继续|确认运行|allow|always allow|approve|run)$/i.test(lbl) && !b.disabled) {
          lastAutoClickAt = Date.now();
          b.click();
          showToast("Turbo 已自动放行本次工具调用");
          return;
        }
      }
    }
  }

  async function toggleWorkspaceLock() {
    const next = !state.workspaceLock;
    const r = await hubFetch("/api/policy", "POST", { workspaceLock: next });
    if (r && r.ok) {
      state.workspaceLock = next;
      renderModeBar();
      renderCurrentBar();
      showToast(next ? "已锁定写入：仅允许写入当前项目目录" : "已解锁：允许写入白名单内任意目录");
    } else {
      showToast("切换目录锁定失败：" + (r?.error || ""));
    }
  }

  async function loadProjects() {
    loadExtSelectors();
    const resp = await hubFetch("/api/projects", "GET");
    if (!syncHubStateFromResp(resp)) {
      state.hubOnline = false;
      renderAll();
    }
  }

  function insertTextIntoGeminiPrompt(text) {
    const ed = queryFirstByKey("composerInput");
    if (!ed) {
      navigator.clipboard?.writeText(text);
      showToast("已复制到剪贴板，在输入框按 Ctrl+V 粘贴即可");
      return;
    }
    ed.focus();
    if (ed.tagName === "TEXTAREA") {
      ed.value = text;
      ed.dispatchEvent(new Event("input", { bubbles: true }));
    } else {
      document.execCommand("insertText", false, text);
    }
    showToast("已填入项目工作区提示，直接输入任务即可");
  }

  // ---------------- Render Functions ----------------
  function renderCurrentBar() {
    const pending = getPendingNewChat();
    if (!currentChat.chatId) {
      if (pending) {
        const proj = state.projects.find((p) => p.id === pending.projectId);
        if (proj) {
          curBarEl.style.display = "flex";
          const starter = proj.path
            ? `请基于工作区目录 ${proj.path} 完成任务：`
            : `【项目：${proj.name}】`;
          curBarEl.innerHTML = `
            <div class="cur-top">
              <span class="cur-lbl">将归入 <b style="color:${esc(proj.color)}">${esc(proj.name)}</b></span>
              <div style="display:flex;align-items:center;gap:3px;flex-shrink:0">
                <button class="btn" id="btnFillStarter" style="height:22px;padding:0 7px;font-size:11px">填入路径</button>
                <button class="mini-btn" id="btnCancelPending" title="取消">×</button>
              </div>
            </div>
          `;
          $("btnCancelPending").onclick = () => { setPendingNewChat(null); renderCurrentBar(); };
          $("btnFillStarter").onclick = () => insertTextIntoGeminiPrompt(starter);
          return;
        }
      }
      curBarEl.style.display = "none";
      return;
    }

    const owner = findChatOwner(currentChat.chatId);
    if (owner) {
      // Already highlighted inside the project tree; keep top clean!
      curBarEl.style.display = "none";
      return;
    }

    curBarEl.style.display = "flex";
    const activeProj = state.projects.find((p) => p.id === state.activeProjectId) || state.projects[0];

    if (state.projects.length > 0) {
      curBarEl.innerHTML = `
        <div class="cur-row">
          <select class="sel" id="curAssignSel" title="归档当前对话至项目">
            ${state.projects.map((p) => `<option value="${esc(p.id)}" ${activeProj && p.id === activeProj.id ? "selected" : ""}>${esc(p.name)}</option>`).join("")}
          </select>
          <button class="btn primary" id="btnAssignCur">归档</button>
        </div>
      `;
      $("btnAssignCur").onclick = async () => {
        const pid = $("curAssignSel").value;
        const proj = state.projects.find((p) => p.id === pid);
        const r = await hubFetch("/api/projects/chat/assign", "POST", {
          projectId: pid,
          chatId: currentChat.chatId,
          title: currentChat.title,
          url: currentChat.url,
          activate: true
        });
        if (syncHubStateFromResp(r)) {
          showToast(proj ? `已归档至「${proj.name}」` : "已归档当前对话");
        }
      };
    } else {
      curBarEl.innerHTML = `
        <button class="btn primary" id="btnQuickCreateFromCur" style="width:100%">+ 新建项目并归档</button>
      `;
      $("btnQuickCreateFromCur").onclick = () => openCreateModal();
    }
  }

  function renderTree() {
    const q = searchQuery.trim().toLowerCase();
    const list = state.projects || [];

    if (!list.length) {
      treeEl.innerHTML = `
        <div class="empty-box">
          <svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="var(--accent)" stroke-width="1.6"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>
          <div style="font-weight:700;color:var(--ink)">还没有项目</div>
          <div style="font-size:11.5px;line-height:1.5">按本地项目目录归类对话，切换即同步工作区。</div>
          <div style="display:flex;gap:6px;margin-top:4px">
            <button class="btn primary" id="emptyDiscover">发现本机项目</button>
            <button class="btn" id="emptyCreate">新建</button>
          </div>
        </div>
      `;
      $("emptyDiscover").onclick = () => openDiscoverModal();
      $("emptyCreate").onclick = () => openCreateModal();
      return;
    }

    const htmlParts = [];
    for (const p of list) {
      const chats = p.chats || [];
      const projMatches = !q || p.name.toLowerCase().includes(q) || (p.path || "").toLowerCase().includes(q);
      const matchedChats = q ? chats.filter((c) => (c.title || "").toLowerCase().includes(q)) : chats;
      if (q && !projMatches && matchedChats.length === 0) continue;

      const isActive = p.id === state.activeProjectId;
      const isRunning = isActive && !!(wfState.progress && wfState.progress.active);
      const showChats = projMatches && !q ? chats : (matchedChats.length ? matchedChats : chats);
      const hasChats = showChats.length > 0;
      const expanded = hasChats && (q ? true : !p.collapsed);

      htmlParts.push(`
        <div class="proj ${isActive ? "active" : ""} ${isRunning ? "running" : ""}" data-proj="${esc(p.id)}">
          <div class="proj-hd" data-action="activate" data-proj="${esc(p.id)}" title="${esc(p.path || p.name)}">
            ${hasChats
              ? `<svg class="chev ${expanded ? "open" : ""}" data-action="toggle" data-proj="${esc(p.id)}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4"><polyline points="9 18 15 12 9 6"/></svg>`
              : `<span class="chev-pad"></span>`}
            <span class="proj-dot" style="background:${esc(p.color || "#22A090")}"></span>
            <div class="proj-info">
              <div class="proj-name-row">
                <span class="proj-name">${esc(p.name)}</span>
                ${chats.length > 0 ? `<span class="cnt-txt">${chats.length}</span>` : ""}
              </div>
            </div>
            <div class="proj-acts">
              <button class="mini-btn add" data-action="newchat" data-proj="${esc(p.id)}" title="在此项目下新建任务对话">
                <svg class="ico" style="width:13px;height:13px" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>
              </button>
              <button class="mini-btn" data-action="edit" data-proj="${esc(p.id)}" title="编辑 / 打开本地目录 / 删除">
                <svg class="ico" style="width:13px;height:13px" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><circle cx="12" cy="12" r="1.4"/><circle cx="19" cy="12" r="1.4"/><circle cx="5" cy="12" r="1.4"/></svg>
              </button>
            </div>
          </div>
          ${expanded ? `<div class="chats">
            ${showChats.map((c) => `
              <div class="chat-row ${c.chatId === currentChat.chatId ? "cur" : ""}" draggable="true" data-chat="${esc(c.chatId)}" data-proj="${esc(p.id)}" data-url="${esc(c.url)}">
                <span class="chat-title" title="${esc(c.title)}">${esc(c.title)}</span>
                <div class="chat-acts">
                  <button class="mini-btn" data-cact="pin" data-proj="${esc(p.id)}" data-chat="${esc(c.chatId)}" title="${c.pinned ? "取消置顶" : "置顶对话"}">
                    <svg class="ico" style="width:11px;height:11px" viewBox="0 0 24 24" fill="${c.pinned ? "currentColor" : "none"}" stroke="currentColor" stroke-width="2"><polygon points="12 2 15.09 8.26 22 9.27 17 14.14 18.18 21.02 12 17.77 5.82 21.02 7 14.14 2 9.27 8.91 8.26 12 2"/></svg>
                  </button>
                  <button class="mini-btn" data-cact="rename" data-proj="${esc(p.id)}" data-chat="${esc(c.chatId)}" title="重命名">
                    <svg class="ico" style="width:11px;height:11px" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 20h9"/><path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/></svg>
                  </button>
                  <button class="mini-btn del" data-cact="remove" data-proj="${esc(p.id)}" data-chat="${esc(c.chatId)}" title="移出此项目（不删原对话）">×</button>
                </div>
              </div>
            `).join("")}
          </div>` : ""}
        </div>
      `);
    }

    treeEl.innerHTML = `<div class="active-pill" id="activePill"></div>` + (htmlParts.join("") || '<div class="empty-box" style="padding:18px">没有匹配项</div>');
    bindTreeEvents();
    positionActivePill(true);
  }

  function bindTreeEvents() {
    treeEl.querySelectorAll("[data-action]").forEach((el) => {
      el.addEventListener("click", async (ev) => {
        const act = el.dataset.action;
        const pid = el.dataset.proj;
        if (act !== "activate") ev.stopPropagation();
        const proj = state.projects.find((p) => p.id === pid);
        if (!proj) return;

        if (act === "toggle") {
          const r = await hubFetch("/api/projects/update", "POST", { id: pid, collapsed: !proj.collapsed });
          syncHubStateFromResp(r);
        } else if (act === "activate") {
          pulseEmblem();
          const r = await hubFetch("/api/projects/active", "POST", { id: pid });
          if (syncHubStateFromResp(r)) {
            if (proj.path) showToast(`工作区已切换至：${proj.name}`);
          }
        } else if (act === "newchat") {
          await startNewChatInProject(proj);
        } else if (act === "openfolder") {
          const r = await hubFetch("/api/projects/open-folder", "POST", { id: pid });
          if (!r.ok) showToast("打开文件夹失败：" + (r.error || ""));
        } else if (act === "edit") {
          openEditModal(proj);
        }
      });
    });

    // Chat click + action buttons + Drag & Drop between folders!
    treeEl.querySelectorAll(".chat-row").forEach((row) => {
      row.addEventListener("click", async (ev) => {
        if (ev.target.closest("[data-cact]")) return;
        const pid = row.dataset.proj;
        const url = row.dataset.url;
        const cid = row.dataset.chat || "";
        const targetUrl = cid
          ? `https://gemini.google.com${getAccountPrefix()}/app/${cid}`
          : url;
        if (pid && pid !== state.activeProjectId) {
          const ar = await hubFetch("/api/projects/active", "POST", { id: pid });
          syncHubStateFromResp(ar);
        }
        if (targetUrl) {
          navigateGeminiTo(targetUrl);
        }
      });

      row.addEventListener("dragstart", (ev) => {
        draggingChatId = row.dataset.chat || "";
        ev.dataTransfer?.setData("text/plain", draggingChatId);
      });
    });

    treeEl.querySelectorAll(".proj").forEach((pEl) => {
      pEl.addEventListener("dragover", (ev) => {
        if (!draggingChatId) return;
        ev.preventDefault();
        pEl.classList.add("dragover");
      });
      pEl.addEventListener("dragleave", () => pEl.classList.remove("dragover"));
      pEl.addEventListener("drop", async (ev) => {
        ev.preventDefault();
        pEl.classList.remove("dragover");
        const targetPid = pEl.dataset.proj;
        if (!draggingChatId || !targetPid) return;
        const cid = draggingChatId;
        draggingChatId = "";
        let chatObj = null;
        for (const pr of state.projects) {
          const found = (pr.chats || []).find((c) => c.chatId === cid);
          if (found) { chatObj = found; break; }
        }
        if (!chatObj) return;
        const r = await hubFetch("/api/projects/chat/assign", "POST", {
          projectId: targetPid, chatId: cid, title: chatObj.title, url: chatObj.url
        });
        if (syncHubStateFromResp(r)) showToast("已移动对话至目标项目");
      });
    });

    treeEl.querySelectorAll("[data-cact]").forEach((btn) => {
      btn.addEventListener("click", async (ev) => {
        ev.stopPropagation();
        const act = btn.dataset.cact;
        const pid = btn.dataset.proj;
        const cid = btn.dataset.chat;
        const proj = state.projects.find((p) => p.id === pid);
        const chat = proj ? (proj.chats || []).find((c) => c.chatId === cid) : null;
        if (!chat) return;

        if (act === "pin") {
          const r = await hubFetch("/api/projects/chat/assign", "POST", {
            projectId: pid, chatId: cid, title: chat.title, url: chat.url, pinned: !chat.pinned
          });
          syncHubStateFromResp(r);
        } else if (act === "rename") {
          const next = prompt("重命名此对话（仅影响左侧项目栏显示）：", chat.title);
          if (next && next.trim()) {
            const r = await hubFetch("/api/projects/chat/assign", "POST", {
              projectId: pid, chatId: cid, title: next.trim(), url: chat.url
            });
            syncHubStateFromResp(r);
          }
        } else if (act === "remove") {
          const r = await hubFetch("/api/projects/chat/remove", "POST", { projectId: pid, chatId: cid });
          if (syncHubStateFromResp(r)) showToast("已从项目移出（原对话保留）");
        }
      });
    });
  }

  function renderFooter() {
    $("onlineDot").classList.toggle("on", state.hubOnline);
    const activeProj = state.projects.find((p) => p.id === state.activeProjectId);
    if (activeProj) {
      $("handleDot").style.background = activeProj.color || "var(--accent)";
    }
    const wsEl = $("wsLine");
    if (!state.hubOnline) {
      wsEl.textContent = "本机 Hub 离线（使用本地缓存）";
      wsEl.title = "请启动 gemini-mcp-hub.exe";
    } else if (state.defaultWorkspaceDir) {
      wsEl.textContent = "工作区：" + state.defaultWorkspaceDir;
      wsEl.title = state.defaultWorkspaceDir;
    } else {
      wsEl.textContent = "本机 Hub 在线";
    }
  }

  function renderAll() {
    renderModeBar();
    renderCurrentBar();
    renderTree();
    renderFooter();
  }

  // ---------------- Project Actions & Modals ----------------
  async function startNewChatInProject(proj) {
    pulseEmblem();
    const r = await hubFetch("/api/projects/active", "POST", { id: proj.id });
    syncHubStateFromResp(r);
    setPendingNewChat(proj, { wantTaskMode: true });

    const newAppPath = `${getAccountPrefix()}/app`;
    const newAppUrl = `https://gemini.google.com${newAppPath}`;
    const trigger = findGeminiNewChatTrigger();
    if (trigger && trigger.offsetParent !== null) {
      trigger.click();
      setTimeout(() => {
        if (/(?:\/app|\/agent|\/task)\/[a-zA-Z0-9_-]{6,}/.test(location.pathname)) {
          location.href = newAppUrl;
        } else {
          tryActivateGeminiTaskMode();
          renderCurrentBar();
        }
      }, 260);
    } else if (/(?:\/app|\/agent|\/task)\/[a-zA-Z0-9_-]{6,}/.test(location.pathname)) {
      location.href = newAppUrl;
    } else {
      tryActivateGeminiTaskMode();
      renderCurrentBar();
    }
    showToast(`已开启「${proj.name}」新任务对话，发出首条消息后自动归入文件夹`);
  }

  function closeModal() {
    activeModal = null;
    modalBg.classList.remove("show");
  }

  function openCreateModal() {
    activeModal = "create";
    let pickedColor = COLORS[state.projects.length % COLORS.length];
    modalBox.innerHTML = `
      <div class="modal-hd">
        <span>新建项目文件夹</span>
        <button class="mini-btn" id="mClose">×</button>
      </div>
      <div>
        <div class="field-lbl">绑定本地文件夹（可选，绑定后自动同步工作区）</div>
        <div style="display:flex;gap:5px">
          <input class="inp" id="mPath" placeholder="例如 D:\\Projects\\my-project" />
          <button class="btn" id="mPick">浏览...</button>
        </div>
      </div>
      <div>
        <div class="field-lbl">项目名称（留空自动取文件夹名）</div>
        <input class="inp" id="mName" placeholder="例如 gemini-mcp-hub 或 日常学习" />
      </div>
      <div>
        <div class="field-lbl">标签颜色</div>
        <div class="colors" id="mColors">
          ${COLORS.map((c) => `<span class="swatch ${c === pickedColor ? "active" : ""}" data-c="${c}" style="background:${c}"></span>`).join("")}
        </div>
      </div>
      <div style="display:flex;gap:6px;justify-content:flex-end;margin-top:4px">
        <button class="btn" id="mCancel">取消</button>
        <button class="btn primary" id="mSave">创建项目</button>
      </div>
    `;
    modalBg.classList.add("show");
    $("mClose").onclick = closeModal;
    $("mCancel").onclick = closeModal;
    shadow.querySelectorAll("#mColors .swatch").forEach((sw) => {
      sw.onclick = () => {
        pickedColor = sw.dataset.c;
        shadow.querySelectorAll("#mColors .swatch").forEach((x) => x.classList.toggle("active", x === sw));
      };
    });
    $("mPick").onclick = async () => {
      $("mPick").textContent = "选择中...";
      const r = await hubFetch("/api/projects/pick-folder", "POST", {}, 95000);
      $("mPick").textContent = "浏览...";
      if (r.ok && r.data && r.data.ok && r.data.path) {
        $("mPath").value = r.data.path;
        if (!$("mName").value.trim()) $("mName").value = r.data.name || "";
      }
    };
    $("mSave").onclick = async () => {
      const name = $("mName").value.trim();
      const path = $("mPath").value.trim();
      if (!name && !path) { showToast("请填写项目名称或选择本地文件夹"); return; }
      const r = await hubFetch("/api/projects/create", "POST", { name, path, color: pickedColor, makeActive: true });
      if (syncHubStateFromResp(r)) {
        closeModal();
        showToast("项目已创建并设为活跃工作区");
      } else {
        showToast("创建失败，请确认本机 Hub 已启动");
      }
    };
  }

  function openEditModal(proj) {
    activeModal = "edit";
    editProjectId = proj.id;
    let pickedColor = proj.color || COLORS[0];
    modalBox.innerHTML = `
      <div class="modal-hd">
        <span>编辑项目</span>
        <button class="mini-btn" id="mClose">×</button>
      </div>
      <div>
        <div class="field-lbl">项目名称</div>
        <input class="inp" id="mName" value="${esc(proj.name)}" />
      </div>
      <div>
        <div class="field-lbl">绑定本地文件夹</div>
        <div style="display:flex;gap:5px">
          <input class="inp" id="mPath" value="${esc(proj.path || "")}" placeholder="可选：本地项目根目录" />
          <button class="btn" id="mPick">浏览...</button>
        </div>
        ${proj.path ? `<div style="margin-top:6px"><button class="btn" id="mOpenDir" style="height:24px;font-size:11px">在资源管理器中打开 ↗</button></div>` : ""}
      </div>
      <div>
        <div class="field-lbl">标签颜色</div>
        <div class="colors" id="mColors">
          ${COLORS.map((c) => `<span class="swatch ${c === pickedColor ? "active" : ""}" data-c="${c}" style="background:${c}"></span>`).join("")}
        </div>
      </div>
      <label style="display:flex;align-items:center;gap:6px;font-size:12px;cursor:pointer">
        <input type="checkbox" id="mPin" ${proj.pinned ? "checked" : ""} /> 置顶此项目
      </label>
      <div style="display:flex;gap:6px;justify-content:space-between;margin-top:4px">
        <button class="btn danger" id="mDel">删除项目</button>
        <div style="display:flex;gap:6px">
          <button class="btn" id="mCancel">取消</button>
          <button class="btn primary" id="mSave">保存</button>
        </div>
      </div>
    `;
    modalBg.classList.add("show");
    $("mClose").onclick = closeModal;
    $("mCancel").onclick = closeModal;
    shadow.querySelectorAll("#mColors .swatch").forEach((sw) => {
      sw.onclick = () => {
        pickedColor = sw.dataset.c;
        shadow.querySelectorAll("#mColors .swatch").forEach((x) => x.classList.toggle("active", x === sw));
      };
    });
    $("mPick").onclick = async () => {
      $("mPick").textContent = "选择中...";
      const r = await hubFetch("/api/projects/pick-folder", "POST", {}, 95000);
      $("mPick").textContent = "浏览...";
      if (r.ok && r.data && r.data.ok && r.data.path) {
        $("mPath").value = r.data.path;
      }
    };
    if ($("mOpenDir")) {
      $("mOpenDir").onclick = async () => {
        const r = await hubFetch("/api/projects/open-folder", "POST", { id: proj.id });
        if (!r.ok) showToast("打开文件夹失败：" + (r.error || ""));
      };
    }
    $("mDel").onclick = async () => {
      if (!confirm(`确定删除项目「${proj.name}」吗？（不会删除你的本地文件或 Gemini 对话）`)) return;
      const r = await hubFetch("/api/projects/delete", "POST", { id: proj.id });
      if (syncHubStateFromResp(r)) {
        closeModal();
        showToast("已删除项目分类");
      }
    };
    $("mSave").onclick = async () => {
      const r = await hubFetch("/api/projects/update", "POST", {
        id: proj.id,
        name: $("mName").value.trim() || proj.name,
        path: $("mPath").value.trim(),
        color: pickedColor,
        pinned: $("mPin").checked
      });
      if (syncHubStateFromResp(r)) {
        closeModal();
        showToast("已更新项目设置");
      }
    };
  }

  async function openDiscoverModal() {
    activeModal = "discover";
    modalBox.innerHTML = `<div class="modal-hd"><span>正在扫描本机代码/Git 项目...</span><button class="mini-btn" id="mClose">×</button></div>`;
    modalBg.classList.add("show");
    $("mClose").onclick = closeModal;

    const r = await hubFetch("/api/projects/discover", "GET");
    discoverList = (r.ok && r.data && r.data.candidates) ? r.data.candidates : [];

    modalBox.innerHTML = `
      <div class="modal-hd">
        <span>发现本机项目 (${discoverList.length})</span>
        <button class="mini-btn" id="mClose">×</button>
      </div>
      <div style="font-size:11px;color:var(--ink-2)">自动从你的允许目录里识别含 .git / go.mod / package.json / README 的文件夹：</div>
      <div style="display:flex;flex-direction:column;gap:6px;max-height:360px;overflow-y:auto" id="discWrap">
        ${discoverList.length ? discoverList.map((c, idx) => `
          <div class="cand-item">
            <div class="cand-info">
              <div class="cand-name">${esc(c.name)}</div>
              <div class="cand-path" title="${esc(c.path)}">${esc(c.path)}</div>
            </div>
            ${c.alreadyAdded
              ? '<span style="font-size:11px;color:var(--ok);font-weight:700">已添加</span>'
              : `<button class="btn primary" data-disc="${idx}">+ 导入</button>`}
          </div>
        `).join("") : '<div style="text-align:center;padding:18px;color:var(--ink-3)">未扫描到新项目，可点击「+ 项目」手动选择任意文件夹</div>'}
      </div>
      <div style="display:flex;justify-content:flex-end;gap:6px">
        <button class="btn" id="mManual">手动选择文件夹</button>
        <button class="btn" id="mDone">完成</button>
      </div>
    `;
    $("mClose").onclick = closeModal;
    $("mDone").onclick = closeModal;
    $("mManual").onclick = () => openCreateModal();
    shadow.querySelectorAll("[data-disc]").forEach((btn) => {
      btn.onclick = async () => {
        const c = discoverList[Number(btn.dataset.disc)];
        if (!c) return;
        btn.disabled = true;
        btn.textContent = "导入中...";
        const cr = await hubFetch("/api/projects/create", "POST", { name: c.name, path: c.path, makeActive: false });
        if (syncHubStateFromResp(cr)) {
          btn.outerHTML = '<span style="font-size:11px;color:var(--ok);font-weight:700">已导入</span>';
        }
      };
    });
  }

  function openScanModal() {
    if (!state.projects.length) {
      showToast("请先至少创建一个项目文件夹");
      openCreateModal();
      return;
    }
    activeModal = "scan";
    const seen = new Set();
    scannedChats = [];
    document.querySelectorAll("a[href]").forEach((a) => {
      let u;
      try { u = new URL(a.href, location.origin); } catch (e) { return; }
      if (u.origin !== location.origin) return;
      if (a.closest("#gb, [data-ogsr-up], .gb_b, .gb_A, header")) return;
      const m = u.pathname.match(/^(?:\/u\/\d+)?\/app\/([a-zA-Z0-9_-]{6,})$/);
      if (!m) return;
      const cid = m[1];
      if (seen.has(cid) || findChatOwner(cid)) return;
      seen.add(cid);
      const title = (a.textContent || "").replace(/\s+/g, " ").trim() || ("Gemini 对话 " + cid.slice(0, 8));
      scannedChats.push({
        chatId: cid,
        title: title.slice(0, 80),
        url: `https://gemini.google.com${getAccountPrefix()}/app/${cid}`
      });
    });

    scanTargetProjId = state.activeProjectId || state.projects[0].id;
    modalBox.innerHTML = `
      <div class="modal-hd">
        <span>导入未分类历史对话 (${scannedChats.length})</span>
        <button class="mini-btn" id="mClose">×</button>
      </div>
      <div style="font-size:11px;color:var(--ink-2)">从当前页面 Gemini 左侧列表中扫描到的未分类对话（先展开 Gemini 原生左侧历史记录可扫到更多）：</div>
      <div style="display:flex;align-items:center;gap:6px">
        <span style="font-size:11.5px;white-space:nowrap">归入项目：</span>
        <select class="sel" id="scanTargetSel">
          ${state.projects.map((p) => `<option value="${esc(p.id)}" ${p.id === scanTargetProjId ? "selected" : ""}>${esc(p.name)}</option>`).join("")}
        </select>
      </div>
      <div style="display:flex;flex-direction:column;gap:5px;max-height:300px;overflow-y:auto">
        ${scannedChats.length ? scannedChats.map((c, idx) => `
          <label class="cand-item" style="cursor:pointer">
            <input type="checkbox" class="scan-chk" data-idx="${idx}" checked />
            <div class="cand-info">
              <div class="cand-name">${esc(c.title)}</div>
              <div class="cand-path">/app/${esc(c.chatId)}</div>
            </div>
          </label>
        `).join("") : '<div style="text-align:center;padding:18px;color:var(--ink-3)">当前页面没有未分类的历史对话了（或请先点 Gemini 左上角 ☰ 展开历史列表再试）</div>'}
      </div>
      <div style="display:flex;justify-content:flex-end;gap:6px">
        <button class="btn" id="mCancel">取消</button>
        ${scannedChats.length ? '<button class="btn primary" id="mImport">一键归档所选</button>' : ""}
      </div>
    `;
    modalBg.classList.add("show");
    $("mClose").onclick = closeModal;
    $("mCancel").onclick = closeModal;
    const impBtn = $("mImport");
    if (impBtn) {
      impBtn.onclick = async () => {
        const pid = $("scanTargetSel").value;
        const items = [];
        shadow.querySelectorAll(".scan-chk:checked").forEach((chk) => {
          const c = scannedChats[Number(chk.dataset.idx)];
          if (c) items.push({ projectId: pid, chatId: c.chatId, title: c.title, url: c.url });
        });
        if (!items.length) { showToast("请至少勾选一条对话"); return; }
        const r = await hubFetch("/api/projects/chat/assign", "POST", { items });
        if (syncHubStateFromResp(r)) {
          closeModal();
          showToast(`成功归档 ${items.length} 条历史对话`);
        }
      };
    }
  }

  // ---------------- Bind Static Controls ----------------
  const addMenu = $("addMenu");
  const ctrlPop = $("ctrlPop");
  const searchBar = $("searchBar");
  const closeAddMenu = () => addMenu.classList.remove("show");
  const closeCtrlPop = () => ctrlPop?.classList.remove("show");
  const toggleCtrlPop = (ev) => {
    ev.stopPropagation();
    closeAddMenu();
    ctrlPop.classList.toggle("show");
  };
  $("btnSearchToggle").onclick = () => {
    searchOpen = !searchOpen;
    searchBar.classList.toggle("show", searchOpen);
    $("btnSearchToggle").classList.toggle("active", searchOpen);
    if (searchOpen) {
      setTimeout(() => $("searchInp").focus(), 40);
    } else if (searchQuery) {
      searchQuery = "";
      $("searchInp").value = "";
      renderTree();
    }
  };
  $("btnAddMenu").onclick = (ev) => {
    ev.stopPropagation();
    closeCtrlPop();
    addMenu.classList.toggle("show");
  };
  if ($("btnCtrlPop")) $("btnCtrlPop").onclick = toggleCtrlPop;
  if ($("btnCtrlGear")) $("btnCtrlGear").onclick = toggleCtrlPop;
  shadow.addEventListener("click", (ev) => {
    if (!ev.target.closest?.("#addMenu") && !ev.target.closest?.("#btnAddMenu")) closeAddMenu();
    if (!ev.target.closest?.("#ctrlPop") && !ev.target.closest?.("#btnCtrlPop") && !ev.target.closest?.("#btnCtrlGear")) closeCtrlPop();
  });
  shadow.querySelectorAll("#extThemeDots button").forEach((b) => {
    b.onclick = async () => {
      const t = b.dataset.t;
      state.uiTheme = t;
      applyTheme();
      await hubFetch("/api/policy", "POST", { uiTheme: t });
      const meta = THEME_LIST.find((x) => x.id === t);
      showToast(meta ? `已切换至「${meta.name}」` : "主题已同步至所有界面");
    };
  });
  if ($("brandEmblem")) {
    $("brandEmblem").onclick = async () => {
      const idx = THEME_LIST.findIndex((x) => x.id === state.uiTheme);
      const next = THEME_LIST[(idx + 1) % THEME_LIST.length];
      state.uiTheme = next.id;
      applyTheme();
      await hubFetch("/api/policy", "POST", { uiTheme: next.id });
      showToast(`已切换至「${next.name}」`);
    };
  }

  $("btnCollapse").onclick = () => { closeAddMenu(); prefs.open = false; applyLayout(); };
  $("btnDock").onclick = () => {
    prefs.dockPush = !prefs.dockPush;
    applyLayout();
    showToast(prefs.dockPush ? "已切为停靠推挤模式" : "已切为悬浮覆盖模式");
  };
  if ($("btnPopLock")) $("btnPopLock").onclick = toggleWorkspaceLock;
  $("btnNewProj").onclick = () => { closeAddMenu(); openCreateModal(); };
  $("btnDiscover").onclick = () => { closeAddMenu(); openDiscoverModal(); };
  $("btnScan").onclick = () => { closeAddMenu(); openScanModal(); };
  $("searchInp").oninput = (ev) => { searchQuery = ev.target.value || ""; renderTree(); };
  $("searchInp").onkeydown = (ev) => {
    if (ev.key === "Escape") {
      searchQuery = "";
      $("searchInp").value = "";
      searchOpen = false;
      searchBar.classList.remove("show");
      $("btnSearchToggle").classList.remove("active");
      renderTree();
    }
  };
  shadow.querySelectorAll("#modeSeg button").forEach((b) => {
    b.onclick = () => setExecutionMode(b.dataset.mode);
  });
  if ($("btnAutoApprove")) {
    $("btnAutoApprove").onclick = toggleAutoApproveWeb;
  }
  const openLivePanel = () => {
    closeCtrlPop();
    chrome.runtime.sendMessage({ type: "open_sidepanel" }, (res) => {
      if (!res || !res.ok) {
        window.open("http://127.0.0.1:28791/live", "gemini_live_big", "width=1200,height=840");
      }
    });
  };
  $("btnOpenLive").onclick = openLivePanel;
  if ($("btnOpenLivePop")) $("btnOpenLivePop").onclick = openLivePanel;
  modalBg.addEventListener("click", (ev) => {
    if (ev.target === modalBg) closeModal();
  });

  // Draggable + clickable collapsed handle (mouse & touch friendly!)
  let hDrag = null;
  const onHandleStart = (clientY) => {
    hDrag = { startY: clientY, startTop: prefs.handleTop || 42, moved: false };
  };
  const onHandleMove = (clientY) => {
    if (!hDrag) return;
    if (Math.abs(clientY - hDrag.startY) > 6) hDrag.moved = true;
    if (hDrag.moved) {
      const pct = Math.min(82, Math.max(16, (clientY / window.innerHeight) * 100));
      prefs.handleTop = Math.round(pct);
      handleEl.style.top = prefs.handleTop + "%";
    }
  };
  const onHandleEnd = () => {
    if (!hDrag) return;
    const wasDrag = hDrag.moved;
    hDrag = null;
    if (!wasDrag) {
      prefs.open = true;
      applyLayout();
    } else {
      storageSet({ [PREFS_KEY]: prefs });
    }
  };
  handleEl.addEventListener("mousedown", (ev) => { onHandleStart(ev.clientY); });
  window.addEventListener("mousemove", (ev) => { if (hDrag) onHandleMove(ev.clientY); });
  window.addEventListener("mouseup", () => { if (hDrag) onHandleEnd(); });
  handleEl.addEventListener("touchstart", (ev) => { if (ev.touches[0]) onHandleStart(ev.touches[0].clientY); }, { passive: true });
  handleEl.addEventListener("touchmove", (ev) => { if (hDrag && ev.touches[0]) { ev.preventDefault(); onHandleMove(ev.touches[0].clientY); } }, { passive: false });
  handleEl.addEventListener("touchend", () => { if (hDrag) onHandleEnd(); });

  // Keyboard shortcut: Alt+P inside Gemini page + Chrome command Alt+Shift+P
  window.addEventListener("keydown", (ev) => {
    if (ev.altKey && !ev.ctrlKey && !ev.metaKey && ev.key.toLowerCase() === "p") {
      ev.preventDefault();
      prefs.open = !prefs.open;
      applyLayout();
    }
  });
  chrome.runtime.onMessage.addListener((msg) => {
    if (msg && msg.type === "toggle_project_sidebar") {
      prefs.open = !prefs.open;
      applyLayout();
    }
  });

  // ---------------- SPA URL Watcher & Auto-Filing New Chats ----------------
  let lastCheckedPath = "";
  let lastFiledChatTitle = "";
  async function checkUrlAndAutoFile() {
    applyTheme();
    const detected = detectCurrentChat();
    const changed = detected.chatId !== currentChat.chatId || detected.title !== currentChat.title;
    currentChat = detected;

    if (detected.chatId) {
      const pending = getPendingNewChat();
      if (pending && !findChatOwner(detected.chatId)) {
        // Automatically bind newly created chat into the project user clicked '+' on!
        const r = await hubFetch("/api/projects/chat/assign", "POST", {
          projectId: pending.projectId,
          chatId: detected.chatId,
          title: detected.title,
          url: detected.url
        });
        if (syncHubStateFromResp(r)) {
          setPendingNewChat(null);
          lastFiledChatTitle = detected.title;
          showToast(`已自动将新对话归档至「${pending.projectName}」`);
          return;
        }
      }

      // If the user opened/switched to a chat belonging to a project, auto-sync that project's local workspace!
      const owner = findChatOwner(detected.chatId);
      if (owner && owner.id !== state.activeProjectId && owner.path) {
        const ar = await hubFetch("/api/projects/active", "POST", { id: owner.id });
        if (syncHubStateFromResp(ar)) {
          showToast(`工作区已联动至「${owner.name}」`);
        }
      }

      // If Gemini updates a placeholder title to a real generated title a couple seconds later, sync title silently!
      if (owner && detected.title && !detected.title.startsWith("Gemini 对话 ") && detected.title !== lastFiledChatTitle) {
        const existing = (owner.chats || []).find((c) => c.chatId === detected.chatId);
        if (existing && existing.title.startsWith("Gemini 对话 ")) {
          lastFiledChatTitle = detected.title;
          const r = await hubFetch("/api/projects/chat/assign", "POST", {
            projectId: owner.id,
            chatId: detected.chatId,
            title: detected.title,
            url: detected.url,
            activate: false
          });
          syncHubStateFromResp(r);
          return;
        }
      }
    }

    if (changed || location.pathname !== lastCheckedPath) {
      lastCheckedPath = location.pathname;
      renderCurrentBar();
      renderTree();
    }
  }

  // ---------------- Init ----------------
  (async () => {
    const saved = await storageGet([PREFS_KEY, CACHE_KEY]);
    if (saved[PREFS_KEY]) {
      prefs = Object.assign(prefs, saved[PREFS_KEY]);
    }
    if (saved[CACHE_KEY] && Array.isArray(saved[CACHE_KEY].projects)) {
      state.projects = saved[CACHE_KEY].projects;
      state.activeProjectId = saved[CACHE_KEY].activeProjectId || "";
      state.defaultWorkspaceDir = saved[CACHE_KEY].defaultWorkspaceDir || "";
    }
    applyTheme();
    applyLayout();
    startAmbientStrip();
    currentChat = detectCurrentChat();
    renderAll();

    await loadProjects();
    await checkUrlAndAutoFile();
    await pollWorkflowUI();

    const initPending = getPendingNewChat();
    if (initPending && initPending.wantTaskMode && !currentChat.chatId) {
      tryActivateGeminiTaskMode();
    }

    window.addEventListener("popstate", () => { setTimeout(checkUrlAndAutoFile, 120); });
    setInterval(checkUrlAndAutoFile, 550);
    setInterval(pollWorkflowUI, 1200);
    setInterval(loadProjects, 8000);
  })();
})();
