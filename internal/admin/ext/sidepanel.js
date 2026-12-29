const ADMIN_URL = "http://127.0.0.1:28791";
const LIVE_URL = `${ADMIN_URL}/live`;
const STATE_URL = `${ADMIN_URL}/api/live/state`;
const PRESET_URL = `${ADMIN_URL}/api/tools/preset`;
const OPEN_CONSOLE_URL = `${ADMIN_URL}/api/open-console-window`;
const frame = document.getElementById("liveFrame");
const offline = document.getElementById("offlineBox");
const quickBar = document.getElementById("quickBar");
const quickToast = document.getElementById("quickToast");
const retryBtn = document.getElementById("retryBtn");
const openAdminBtn = document.getElementById("openAdminBtn");
let connected = false;
let toastTimer = null;

function showToast(msg, isErr = false) {
  if (!quickToast) return;
  quickToast.textContent = msg;
  quickToast.classList.toggle("err", isErr);
  quickToast.style.display = "block";
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => { quickToast.style.display = "none"; }, 2600);
}

async function applyPreset(preset, label) {
  try {
    const r = await fetch(PRESET_URL, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ preset }),
    });
    if (!r.ok) throw new Error(await r.text());
    const data = await r.json().catch(() => ({}));
    showToast(`已切换：${label}（${data.enabledCount ?? ""} 个可用）`);
  } catch (e) {
    showToast(`切换失败：${e.message}`, true);
  }
}

document.querySelectorAll("[data-preset]").forEach(btn => {
  btn.addEventListener("click", () => {
    const p = btn.dataset.preset;
    if (p === "full" && !confirm("「全功能」会启用终端与桌面控制等全部工具，确定切换吗？")) return;
    applyPreset(p, btn.textContent);
  });
});

if (openAdminBtn) {
  openAdminBtn.addEventListener("click", async () => {
    try {
      const r = await fetch(OPEN_CONSOLE_URL, { method: "POST" });
      if (!r.ok) throw new Error(await r.text());
      const data = await r.json().catch(() => ({}));
      showToast(data.reused ? "已切换到已打开的控制台窗口" : "已在独立窗口打开控制台");
    } catch (e) {
      window.open(ADMIN_URL, "_blank");
    }
  });
}

async function checkHub() {
  try {
    const ctrl = new AbortController();
    const t = setTimeout(() => ctrl.abort(), 1500);
    const r = await fetch(STATE_URL, { signal: ctrl.signal, cache: "no-store" });
    clearTimeout(t);
    if (r.ok) {
      if (!connected) {
        connected = true;
        frame.src = LIVE_URL;
        frame.style.display = "block";
        offline.style.display = "none";
        if (quickBar) quickBar.classList.add("online");
      }
      return;
    }
  } catch (e) {}
  if (connected) {
    connected = false;
    frame.removeAttribute("src");
    frame.style.display = "none";
    offline.style.display = "flex";
    if (quickBar) quickBar.classList.remove("online");
  }
}

retryBtn.addEventListener("click", checkHub);
checkHub();
setInterval(checkHub, 4000);
