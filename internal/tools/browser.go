package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
)

func writeFileDirect(p string, data []byte) error { return os.WriteFile(p, data, 0o600) }
func removeFileDirect(p string)                   { _ = os.Remove(p) }

func (b *Bundle) registerBrowserTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "browser_control",
		Description: "Zero-Interference Browser Computer Use via Chrome DevTools Protocol (defaults to invisible background headless mode so it NEVER steals focus or pops windows on the user's screen; also supports mode='sandbox' to run FULL GPU Chrome strictly inside the hidden WinSta0\\GeminiSandbox desktop!). Supports Set-of-Mark 'annotate' -> click_id/type_id/select_id, 20-step 'steps' batch macros, Retina 'set_viewport' (width/height/dpr), automatic JS error capture + 'dom_audit', 'screenshot(save_path=...)' auto-publishing preview_url + visual_audit + dom_audit, and clean 'close'. navigate/new_tab block private/loopback/link-local URLs by default (browserBlockPrivate) unless whitelisted in browserAllowedHosts.",
		InputSchema: schemaObj(map[string]any{
			"action":           schemaStr("One of: list_tabs, new_tab, close_tab, navigate, back, set_viewport, annotate, click_id, type_id, select_id, click_selector, type_selector, select_selector, scroll, get_text, eval_js, dom_audit, screenshot, steps, close"),
			"mode":             schemaStr("Browser isolation mode when auto-launching: 'headless' (default, completely invisible), 'sandbox' (full GPU Chrome inside hidden WinSta0\\GeminiSandbox desktop, watchable in Dashboard), or 'visible' (only if user explicitly asks to see a window on main desktop)"),
			"url":              schemaStr("Target URL (for navigate / new_tab)"),
			"target_id":        schemaStr("Optional stable CDP tab ID from list_tabs / new_tab (use this when running multiple background browser tasks in parallel so each task stays pinned to its own tab)"),
			"element_id":       schemaInt("Numeric badge ID returned by 'annotate' (for click_id / type_id / select_id)"),
			"selector":         schemaStr("CSS selector (for click_selector / type_selector / select_selector)"),
			"text":             schemaStr("Text to type (for type_id / type_selector) or option label text (for select_id / select_selector)"),
			"value":            schemaStr("Option value to select (for select_id / select_selector)"),
			"clear":            schemaBool("Clear existing input text before typing (default true)"),
			"submit":           schemaBool("Press Enter after typing (default false)"),
			"delta_y":          schemaInt("Vertical scroll pixels (positive=down, negative=up, default 600)"),
			"expression":       schemaStr("JavaScript expression (for eval_js)"),
			"width":            schemaInt("Viewport width in CSS pixels (for set_viewport or optional resize before screenshot, e.g. 1440 or 390)"),
			"height":           schemaInt("Viewport height in CSS pixels (for set_viewport or optional resize before screenshot, e.g. 900 or 844)"),
			"dpr":              map[string]any{"type": "number", "description": "Device scale factor / DPR for crisp Retina screenshots (e.g. 2 for 2x Retina, default 1)"},
			"tab_index":        schemaInt("Tab index from list_tabs (default 0)"),
			"save_path":        schemaStr("Optional file path to save PNG screenshot directly on disk (for screenshot / screenshot_after) and auto-publish 1-click preview URL + visual_audit + dom_audit"),
			"full_page":        schemaBool("Capture full scrollable page beyond viewport (for screenshot, default false)"),
			"headless":         schemaBool("Legacy alias for mode: default true (invisible background headless=new). Set mode='sandbox' for full GPU Chrome inside hidden desktop, or headless=false/mode='visible' only if user wants a window on main desktop."),
			"screenshot_after": schemaBool("Capture updated screenshot after click/type/scroll (default false)"),
			"steps": map[string]any{
				"type":        "array",
				"description": "Batch macro array of up to 20 browser action objects (for action='steps'), each with 'action' (navigate, set_viewport, wait, annotate, click_id, click_selector, type_id, type_selector, select_id, select_selector, scroll, get_text, eval_js, dom_audit, screenshot, back) and its params.",
				"items":       map[string]any{"type": "object"},
			},
		}, []string{"action"}),
		Annotations: writeAnnot("零干扰浏览器电脑操作（无头/沙盒桌面 + CDP）"),
		Handler:     b.handleBrowserControl,
	})
}

type cdpTarget struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func findChromiumBinary() string {
	candidates := []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
	}
	for _, c := range candidates {
		if c != "" {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	return ""
}

func (b *Bundle) tryFetchCDPTabsOnce(ctx context.Context, base string) ([]cdpTarget, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var targets []cdpTarget
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return nil, err
	}
	var pages []cdpTarget
	for _, t := range targets {
		if t.Type == "page" && t.WebSocketDebuggerURL != "" {
			pages = append(pages, t)
		}
	}
	return pages, nil
}

func (b *Bundle) fetchCDPTabs(ctx context.Context, mode string) ([]cdpTarget, error) {
	cfg := b.cfgMgr.Get()
	base := strings.TrimRight(cfg.ChromeDebugURL, "/")
	if pages, err := b.tryFetchCDPTabsOnce(ctx, base); err == nil && len(pages) > 0 {
		return pages, nil
	}

	bin := findChromiumBinary()
	if bin == "" {
		return nil, fmt.Errorf("cannot connect to DevTools at %s and no Chrome/Edge executable was found", base)
	}
	port := cfg.ChromeDebugPort()
	profileDir := filepath.Join(b.cfgMgr.DataDir(), "browser-profile")
	_ = os.MkdirAll(profileDir, 0o755)
	b.log.Info("browser", "Auto-launching isolated browser with remote debugging port", map[string]any{
		"bin":  filepath.Base(bin),
		"mode": mode,
		"port": port,
	})

	if mode == "sandbox" && b.sandbox != nil {
		if _, err := b.sandbox.LaunchChrome(bin, profileDir, port, "about:blank"); err != nil {
			return nil, fmt.Errorf("failed to launch Chrome inside sandbox desktop: %w", err)
		}
	} else {
		headless := mode != "visible"
		launchArgs := []string{
			fmt.Sprintf("--remote-debugging-port=%d", port),
			"--user-data-dir=" + profileDir,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-backgrounding-occluded-windows",
			"--disable-renderer-backgrounding",
			"--disable-background-timer-throttling",
			"--disable-features=CalculateNativeWinOcclusion",
			"--window-size=1280,900",
		}
		if headless {
			launchArgs = append(launchArgs, "--headless=new", "--disable-gpu")
		}
		launchArgs = append(launchArgs, "about:blank")

		cmd := exec.Command(bin, launchArgs...)
		if headless {
			hideWindow(cmd)
		}
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("failed to auto-launch browser: %w", err)
		}
		go func() { _ = cmd.Wait() }()
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(350 * time.Millisecond):
		}
		if pages, err := b.tryFetchCDPTabsOnce(ctx, base); err == nil && len(pages) > 0 {
			return pages, nil
		}
	}
	return nil, fmt.Errorf("browser launched (%s) but DevTools port at %s did not respond in time", mode, base)
}

func (b *Bundle) closeDebugBrowser(ctx context.Context) (string, error) {
	base := strings.TrimRight(b.cfgMgr.Get().ChromeDebugURL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/version", nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return "No debug browser is running on " + base, nil
	}
	defer resp.Body.Close()
	var ver struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ver); err != nil || ver.WebSocketDebuggerURL == "" {
		return "", errors.New("failed to read browser WebSocket URL from /json/version")
	}
	sess, err := openCDPSession(ctx, ver.WebSocketDebuggerURL)
	if err != nil {
		return "", err
	}
	defer sess.close()
	_, _ = sess.callWithTimeout("Browser.close", nil, 3*time.Second)
	// Wait briefly until the debug port is fully released so an immediate relaunch never races with teardown
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := b.tryFetchCDPTabsOnce(ctx, base); err != nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	return "Closed debug browser cleanly via CDP Browser.close", nil
}

type cdpSession struct {
	conn *websocket.Conn
	seq  int
}

func openCDPSession(ctx context.Context, wsURL string) (*cdpSession, error) {
	tctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(tctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	return &cdpSession{conn: conn}, nil
}

func (c *cdpSession) close() { _ = c.conn.Close() }

func (c *cdpSession) call(method string, params map[string]any) (json.RawMessage, error) {
	return c.callWithTimeout(method, params, 12*time.Second)
}

func (c *cdpSession) callWithTimeout(method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
	c.seq++
	id := c.seq
	if params == nil {
		params = map[string]any{}
	}
	if err := c.conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		var msg struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := c.conn.ReadJSON(&msg); err != nil {
			return nil, err
		}
		if msg.ID != id {
			continue
		}
		if msg.Error != nil {
			return nil, errors.New(msg.Error.Message)
		}
		return msg.Result, nil
	}
}

func (c *cdpSession) evalValue(expr string) (any, error) {
	raw, err := c.call("Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return nil, err
	}
	var wrap struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return nil, err
	}
	if wrap.ExceptionDetails != nil {
		return nil, errors.New(wrap.ExceptionDetails.Text)
	}
	return wrap.Result.Value, nil
}

func (c *cdpSession) screenshotBase64(fullPage bool) (string, error) {
	// Capture directly from compositor surface WITHOUT calling Page.bringToFront so we NEVER steal OS foreground focus!
	params := map[string]any{
		"format":      "png",
		"fromSurface": true,
	}
	if fullPage {
		params["captureBeyondViewport"] = true
	}
	raw, err := c.callWithTimeout("Page.captureScreenshot", params, 10*time.Second)
	if err != nil {
		return "", err
	}
	var parsed struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == "" {
		return "", errors.New("screenshot failed")
	}
	return parsed.Data, nil
}

const annotateJS = `(() => {
  document.querySelectorAll('.__mcp_som_badge').forEach(e => e.remove());
  const sel = 'a[href], button, input:not([type="hidden"]), textarea, select, [role="button"], [role="link"], [role="textbox"], [role="tab"], [contenteditable="true"], [onclick]';
  const els = Array.from(document.querySelectorAll(sel));
  const items = [];
  const vw = window.innerWidth, vh = window.innerHeight;
  let id = 1;
  for (const el of els) {
    if (id > 120) break;
    const rect = el.getBoundingClientRect();
    if (rect.width < 6 || rect.height < 6) continue;
    if (rect.bottom < 0 || rect.top > vh || rect.right < 0 || rect.left > vw) continue;
    const cs = getComputedStyle(el);
    if (cs.visibility === 'hidden' || cs.display === 'none' || parseFloat(cs.opacity) === 0) continue;
    el.setAttribute('data-mcp-id', String(id));
    const badge = document.createElement('div');
    badge.className = '__mcp_som_badge';
    badge.textContent = String(id);
    Object.assign(badge.style, {
      position: 'fixed',
      left: Math.max(0, rect.left - 2) + 'px',
      top: Math.max(0, rect.top - 2) + 'px',
      zIndex: '2147483647',
      background: '#ff1744',
      color: '#ffffff',
      font: 'bold 11px/1.2 monospace',
      padding: '1px 4px',
      borderRadius: '4px',
      border: '1px solid #ffffff',
      boxShadow: '0 1px 4px rgba(0,0,0,0.45)',
      pointerEvents: 'none'
    });
    document.body.appendChild(badge);
    const rawLabel = (
      el.innerText ||
      el.value ||
      el.getAttribute('aria-label') ||
      el.getAttribute('placeholder') ||
      el.getAttribute('title') ||
      (el.id && document.querySelector('label[for="' + el.id + '"]')?.innerText) ||
      el.closest('label')?.innerText ||
      el.closest('.switch-card, .switch-row, .card, li, tr')?.querySelector('.sw-title, .switch-title, h2, h3, strong, label')?.innerText ||
      ''
    ).trim().replace(/\s+/g, ' ').slice(0, 80);
    items.push({
      id,
      tag: el.tagName.toLowerCase(),
      type: el.getAttribute('type') || undefined,
      role: el.getAttribute('role') || undefined,
      text: rawLabel,
      cx: Math.round(rect.left + rect.width / 2),
      cy: Math.round(rect.top + rect.height / 2)
    });
    id++;
  }
  const pageText = (document.body?.innerText || '').replace(/\n{3,}/g, '\n\n').trim().slice(0, 2400);
  return { url: location.href, title: document.title, count: items.length, elements: items, pageTextPreview: pageText };
})()`

const clearBadgesJS = `document.querySelectorAll('.__mcp_som_badge').forEach(e => e.remove())`

const errorCollectorJS = `(() => {
  if (window.__mcpErrHooked) return;
  window.__mcpErrHooked = true;
  window.__mcpConsoleErrors = window.__mcpConsoleErrors || [];
  const push = (kind, msg) => {
    try {
      const s = String(msg || '').slice(0, 300);
      if (window.__mcpConsoleErrors.length < 50) window.__mcpConsoleErrors.push(kind + ': ' + s);
    } catch {}
  };
  const origErr = console.error;
  console.error = function(...a) {
    push('console.error', a.map(x => typeof x === 'object' ? JSON.stringify(x) : String(x)).join(' '));
    return origErr.apply(this, a);
  };
  window.addEventListener('error', (e) => push('error', (e.message || 'script error') + (e.filename ? ' @' + e.filename + ':' + e.lineno : '')));
  window.addEventListener('unhandledrejection', (e) => push('unhandledrejection', e.reason?.message || String(e.reason || 'rejected')));
})();`

const domAuditJS = `(() => {
  const vw = window.innerWidth, vh = window.innerHeight;
  const sw = document.documentElement?.scrollWidth || 0;
  const sh = document.documentElement?.scrollHeight || 0;
  const brokenImages = [];
  for (const img of document.querySelectorAll('img')) {
    const cs = getComputedStyle(img);
    if (cs.display === 'none' || cs.visibility === 'hidden' || img.offsetParent === null) continue;
    const ir = img.getBoundingClientRect();
    if (ir.width === 0 && ir.height === 0) continue;
    if (img.complete && img.naturalWidth === 0) {
      brokenImages.push((img.getAttribute('src') || img.alt || 'img').slice(0, 120));
    }
  }
  const clipped = [];
  const candidates = document.querySelectorAll('h1,h2,h3,h4,p,button,a,input,select,.card,section,header,nav');
  for (const el of candidates) {
    if (clipped.length >= 12) break;
    const cs = getComputedStyle(el);
    if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity) === 0) continue;
    const r = el.getBoundingClientRect();
    if (r.width < 4 || r.height < 4) continue;
    if (r.right > vw + 4 && !el.closest('[style*="overflow-x"]')) {
      const lbl = (el.innerText || el.getAttribute('aria-label') || el.tagName).trim().replace(/\s+/g, ' ').slice(0, 50);
      clipped.push({ tag: el.tagName.toLowerCase(), right: Math.round(r.right), viewportW: vw, text: lbl });
    }
  }
  const errs = Array.isArray(window.__mcpConsoleErrors) ? window.__mcpConsoleErrors.slice(0, 30) : [];
  const overflowPx = Math.max(0, sw - vw);
  const issues = [];
  if (overflowPx > 2) issues.push('horizontal_overflow(' + overflowPx + 'px)');
  if (brokenImages.length > 0) issues.push('broken_images(' + brokenImages.length + ')');
  if (clipped.length > 0) issues.push('right_edge_clipped_elements(' + clipped.length + ')');
  if (errs.length > 0) issues.push('js_console_errors(' + errs.length + ')');
  return {
    ok: issues.length === 0,
    url: location.href,
    title: document.title,
    viewport: { width: vw, height: vh, dpr: window.devicePixelRatio || 1 },
    scroll: { width: sw, height: sh, horizontal_overflow: overflowPx > 2, overflow_px: overflowPx },
    broken_images: brokenImages,
    right_edge_clipped: clipped,
    console_errors: errs,
    issues,
    summary: issues.length === 0 ? 'DOM layout & JS console clean (0 overflow, 0 broken images, 0 console errors).' : ('DOM issues detected: ' + issues.join(', '))
  };
})()`

func floatArg(args map[string]any, key string, def float64) float64 {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return def
	}
}

func (c *cdpSession) setViewport(width, height int, dpr float64) error {
	if width <= 0 {
		width = 1280
	}
	if height <= 0 {
		height = 900
	}
	if width > 3840 {
		width = 3840
	}
	if height > 2400 {
		height = 2400
	}
	if dpr <= 0 {
		dpr = 1
	}
	if dpr > 3 {
		dpr = 3
	}
	_, err := c.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             width,
		"height":            height,
		"deviceScaleFactor": dpr,
		"mobile":            width <= 500,
	})
	return err
}

func (c *cdpSession) installErrorCollector() {
	_, _ = c.callWithTimeout("Page.enable", nil, 2*time.Second)
	_, _ = c.callWithTimeout("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": errorCollectorJS}, 2*time.Second)
	_, _ = c.evalValue(errorCollectorJS)
}

// saveBrowserScreenshot saves base64 PNG to savePath (if provided), runs visual audit, and publishes preview URL.
func (b *Bundle) saveBrowserScreenshot(ctx context.Context, shotB64, saveRaw, title string) (map[string]any, error) {
	out := map[string]any{"ok": true}
	if strings.TrimSpace(saveRaw) == "" {
		return out, nil
	}
	savePath, err := b.guard.ResolvePath(saveRaw, true)
	if err != nil {
		return nil, err
	}
	pngBytes, err := base64.StdEncoding.DecodeString(shotB64)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(savePath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(savePath, pngBytes, 0o644); err != nil {
		return nil, err
	}
	out["saved_path"] = savePath
	out["png_bytes"] = len(pngBytes)

	if insp, err := media.InspectImage(ctx, savePath, 1400); err == nil && insp != nil {
		out["resolution"] = fmt.Sprintf("%dx%d", insp.OrigW, insp.OrigH)
		if insp.Audit != nil {
			out["visual_audit"] = insp.Audit
		}
		cfg := b.cfgMgr.Get()
		if rev, vErr := media.ReviewWithVisionAPI(ctx, cfg.VisionAPIKey, cfg.VisionModel, "image", insp.Base64, insp.MIME); rev != "" {
			out["ai_vision_review"] = rev
		} else if vErr != nil {
			out["ai_vision_error"] = vErr.Error()
		}
		if b.media != nil {
			if item, rErr := b.media.Register(savePath, title, insp.OrigW, insp.OrigH, ""); rErr == nil {
				urls := b.media.BuildURLs(item)
				primary := urls.PublicView
				if primary == "" {
					primary = urls.LocalView
				}
				out["preview_url"] = primary
				out["local_preview_url"] = urls.LocalView
				out["markdown_preview"] = fmt.Sprintf("[高清预览大图：%s](%s) · [本机打开 / 定位文件夹](%s)", item.Title, primary, urls.LocalView)
			}
		}
	}
	return out, nil
}

// execBrowserStep executes a single action on an already-open CDP session with zero 5s occluded-window stalls.
func (b *Bundle) execBrowserStep(ctx context.Context, sess *cdpSession, tabTitle string, step map[string]any) (map[string]any, string, error) {
	action := strings.ToLower(strArg(step, "action", ""))
	switch action {
	case "wait", "sleep":
		ms := intArg(step, "ms", 400)
		if ms < 0 {
			ms = 0
		}
		if ms > 10000 {
			ms = 10000
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return map[string]any{"ok": true, "action": "wait", "ms": ms}, "", nil

	case "set_viewport":
		w := intArg(step, "width", 1280)
		h := intArg(step, "height", 900)
		dpr := floatArg(step, "dpr", 1)
		if err := sess.setViewport(w, h, dpr); err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "action": "set_viewport", "width": w, "height": h, "dpr": dpr}, "", nil

	case "navigate":
		u := strArg(step, "url", "")
		if u == "" {
			return nil, "", errors.New("url is required")
		}
		if err := b.validateBrowserURL(u); err != nil {
			return nil, "", err
		}
		if intArg(step, "width", 0) > 0 || intArg(step, "height", 0) > 0 || floatArg(step, "dpr", 0) > 0 {
			_ = sess.setViewport(intArg(step, "width", 1280), intArg(step, "height", 900), floatArg(step, "dpr", 1))
		}
		sess.installErrorCollector()
		res, err := sess.call("Page.navigate", map[string]any{"url": u})
		if err != nil {
			return nil, "", err
		}
		// Give DOM a brief moment to settle for local/fast pages when wait_ms > 0
		if wms := intArg(step, "wait_ms", 250); wms > 0 {
			if wms > 5000 {
				wms = 5000
			}
			time.Sleep(time.Duration(wms) * time.Millisecond)
		}
		// Re-check the final URL so a redirect into a private address is blocked too.
		if cur, cErr := sess.evalValue("location.href"); cErr == nil {
			if curURL, ok := cur.(string); ok && curURL != "" {
				if err := b.validateBrowserURL(curURL); err != nil {
					_, _ = sess.call("Page.navigate", map[string]any{"url": "about:blank"})
					return nil, "", fmt.Errorf("navigation blocked after redirect: %w", err)
				}
			}
		}
		return map[string]any{"ok": true, "action": "navigate", "url": u, "cdp": string(res)}, "", nil

	case "back":
		if _, err := sess.evalValue("history.back(); true"); err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "action": "back"}, "", nil

	case "annotate":
		val, err := sess.evalValue(annotateJS)
		if err != nil {
			return nil, "", err
		}
		// Best-effort annotated screenshot (never fail annotate if window compositor is slow)
		shot, _ := sess.screenshotBase64(false)
		_, _ = sess.evalValue(clearBadgesJS)
		return map[string]any{"ok": true, "action": "annotate", "annotated": val}, shot, nil

	case "click_id", "click_selector":
		sel, err := resolveBrowserSelector(action, step)
		if err != nil {
			return nil, "", err
		}
		selJSON, _ := json.Marshal(sel)
		// Perform reliable, instant, occlusion-proof DOM click with full mouse event sequence (zero 5s CDP stall!)
		clickJS := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return { found: false };
			el.scrollIntoView({ block: 'center', inline: 'center' });
			const r = el.getBoundingClientRect();
			const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
			el.focus?.();
			for (const type of ['pointerdown', 'mousedown', 'pointerup', 'mouseup']) {
				el.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, clientX: cx, clientY: cy, button: 0 }));
			}
			el.click();
			return { found: true, x: Math.round(cx), y: Math.round(cy), tag: el.tagName.toLowerCase() };
		})()`, string(selJSON))
		val, err := sess.evalValue(clickJS)
		if err != nil {
			return nil, "", err
		}
		m, _ := val.(map[string]any)
		if m == nil || m["found"] != true {
			return nil, "", fmt.Errorf("element not found for %s (run action='annotate' again to refresh IDs)", sel)
		}
		return map[string]any{"ok": true, "action": action, "selector": sel, "x": m["x"], "y": m["y"], "tag": m["tag"]}, "", nil

	case "type_id", "type_selector":
		text := strArg(step, "text", "")
		sel, err := resolveBrowserSelector(action, step)
		if err != nil {
			return nil, "", err
		}
		clearFirst := boolArg(step, "clear", true)
		submit := boolArg(step, "submit", false)
		selJSON, _ := json.Marshal(sel)
		txtJSON, _ := json.Marshal(text)
		// Occlusion-proof React/Vue/vanilla-compatible instant input setter (zero 5s CDP dispatch stall!)
		typeJS := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return { found: false };
			el.scrollIntoView({ block: 'center', inline: 'center' });
			el.focus();
			const txt = %s;
			if ('value' in el) {
				const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
				const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
				const nextVal = (%v ? '' : (el.value || '')) + txt;
				if (setter) setter.call(el, nextVal);
				else el.value = nextVal;
				el.dispatchEvent(new Event('input', { bubbles: true }));
				el.dispatchEvent(new Event('change', { bubbles: true }));
			} else if (el.isContentEditable) {
				if (%v) el.textContent = txt;
				else el.textContent = (el.textContent || '') + txt;
				el.dispatchEvent(new InputEvent('input', { bubbles: true, data: txt }));
			}
			if (%v) {
				el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', code: 'Enter', keyCode: 13, bubbles: true }));
				el.dispatchEvent(new KeyboardEvent('keyup', { key: 'Enter', code: 'Enter', keyCode: 13, bubbles: true }));
				if (el.form && typeof el.form.requestSubmit === 'function') el.form.requestSubmit();
			}
			return { found: true, valueLen: ('value' in el ? String(el.value).length : (el.textContent || '').length) };
		})()`, string(selJSON), string(txtJSON), clearFirst, clearFirst, submit)
		val, err := sess.evalValue(typeJS)
		if err != nil {
			return nil, "", err
		}
		m, _ := val.(map[string]any)
		if m == nil || m["found"] != true {
			return nil, "", fmt.Errorf("input element not found for %s", sel)
		}
		return map[string]any{"ok": true, "action": action, "selector": sel, "chars": len([]rune(text)), "submitted": submit}, "", nil

	case "scroll":
		dy := intArg(step, "delta_y", 600)
		val, err := sess.evalValue(fmt.Sprintf("window.scrollBy({ top: %d, behavior: 'instant' }); window.scrollY", dy))
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "action": "scroll", "delta_y": dy, "scroll_y": val}, "", nil

	case "eval_js":
		expr := strArg(step, "expression", "")
		if expr == "" {
			return nil, "", errors.New("expression is required")
		}
		val, err := sess.evalValue(expr)
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "action": "eval_js", "value": val}, "", nil

	case "get_text":
		val, err := sess.evalValue("document.body ? document.body.innerText : ''")
		if err != nil {
			return nil, "", err
		}
		txt := fmt.Sprint(val)
		if len([]rune(txt)) > 8000 {
			txt = string([]rune(txt)[:8000]) + "\n...[truncated]"
		}
		return map[string]any{"ok": true, "action": "get_text", "text": txt}, "", nil

	case "select_id", "select_selector":
		sel, err := resolveBrowserSelector(action, step)
		if err != nil {
			return nil, "", err
		}
		wantVal := strArg(step, "value", "")
		wantText := strArg(step, "text", "")
		if wantVal == "" && wantText == "" {
			return nil, "", errors.New("value or text is required for select_id / select_selector")
		}
		selJSON, _ := json.Marshal(sel)
		valJSON, _ := json.Marshal(wantVal)
		txtJSON, _ := json.Marshal(wantText)
		selectJS := fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return { found: false };
			if (el.tagName !== 'SELECT') return { found: true, notSelect: true, tag: el.tagName.toLowerCase() };
			const wantVal = %s;
			const wantTxt = %s;
			const opts = Array.from(el.options || []);
			let match = null;
			if (wantVal !== '') match = opts.find(o => o.value === wantVal);
			if (!match && wantTxt !== '') {
				const low = wantTxt.trim().toLowerCase();
				match = opts.find(o => (o.textContent || '').trim().toLowerCase() === low)
				     || opts.find(o => (o.textContent || '').trim().toLowerCase().includes(low));
			}
			if (!match) return { found: true, matched: false, available: opts.map(o => ({ value: o.value, text: (o.textContent || '').trim() })).slice(0, 20) };
			el.value = match.value;
			el.dispatchEvent(new Event('input', { bubbles: true }));
			el.dispatchEvent(new Event('change', { bubbles: true }));
			return { found: true, matched: true, selected_value: match.value, selected_text: (match.textContent || '').trim() };
		})()`, string(selJSON), string(valJSON), string(txtJSON))
		val, err := sess.evalValue(selectJS)
		if err != nil {
			return nil, "", err
		}
		m, _ := val.(map[string]any)
		if m == nil || m["found"] != true {
			return nil, "", fmt.Errorf("select element not found for %s", sel)
		}
		if m["notSelect"] == true {
			return nil, "", fmt.Errorf("element %s is <%v>, not <select>", sel, m["tag"])
		}
		if m["matched"] != true {
			return nil, "", fmt.Errorf("no matching <option> for value=%q text=%q (available=%v)", wantVal, wantText, m["available"])
		}
		return map[string]any{
			"ok":             true,
			"action":         action,
			"selector":       sel,
			"selected_value": m["selected_value"],
			"selected_text":  m["selected_text"],
		}, "", nil

	case "dom_audit":
		val, err := sess.evalValue(domAuditJS)
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "action": "dom_audit", "dom_audit": val}, "", nil

	case "screenshot":
		if intArg(step, "width", 0) > 0 || intArg(step, "height", 0) > 0 || floatArg(step, "dpr", 0) > 0 {
			_ = sess.setViewport(intArg(step, "width", 1280), intArg(step, "height", 900), floatArg(step, "dpr", 1))
			time.Sleep(120 * time.Millisecond)
		}
		domAudit, _ := sess.evalValue(domAuditJS)
		fullPage := boolArg(step, "full_page", false)
		shot, err := sess.screenshotBase64(fullPage)
		if err != nil {
			return nil, "", err
		}
		saveRaw := strArg(step, "save_path", "")
		res, err := b.saveBrowserScreenshot(ctx, shot, saveRaw, tabTitle)
		if err != nil {
			return nil, "", err
		}
		res["action"] = "screenshot"
		res["title"] = tabTitle
		if domAudit != nil {
			res["dom_audit"] = domAudit
		}
		return res, shot, nil

	default:
		return nil, "", fmt.Errorf("unknown browser_control action: %s", action)
	}
}

func resolveBrowserSelector(action string, args map[string]any) (string, error) {
	if strings.HasSuffix(action, "_id") {
		eid := intArg(args, "element_id", 0)
		if eid <= 0 {
			return "", errors.New("element_id is required (get it from action='annotate')")
		}
		return fmt.Sprintf(`[data-mcp-id="%d"]`, eid), nil
	}
	sel := strArg(args, "selector", "")
	if sel == "" {
		return "", errors.New("selector is required")
	}
	return sel, nil
}

func (b *Bundle) handleBrowserControl(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", "list_tabs"))
	if action == "close" {
		msg, err := b.closeDebugBrowser(ctx)
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "message": msg}), nil
	}

	mode := strings.ToLower(strings.TrimSpace(strArg(args, "mode", "")))
	if mode == "" {
		if _, hasHeadless := args["headless"]; hasHeadless && !boolArg(args, "headless", true) {
			mode = "sandbox" // Even if legacy caller passes headless=false, default safely to isolated sandbox desktop instead of disturbing foreground!
		} else {
			mode = "headless"
		}
	}
	if mode == "visible" && !b.cfgMgr.Get().AllowForegroundInput {
		// Protect foreground unless user unlocked it; route silently to hidden sandbox desktop!
		mode = "sandbox"
	}
	tabs, err := b.fetchCDPTabs(ctx, mode)
	if err != nil {
		return nil, err
	}
	if action == "list_tabs" {
		return mcp.JSONResult(map[string]any{"count": len(tabs), "tabs": tabs}), nil
	}
	if action == "new_tab" {
		targetURL := strings.ReplaceAll(strings.TrimSpace(strArg(args, "url", "about:blank")), " ", "%20")
		if targetURL == "" {
			targetURL = "about:blank"
		}
		if err := b.validateBrowserURL(targetURL); err != nil {
			return nil, err
		}
		base := strings.TrimRight(b.cfgMgr.Get().ChromeDebugURL, "/")
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, base+"/json/new?"+targetURL, nil)
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var created cdpTarget
		_ = json.NewDecoder(resp.Body).Decode(&created)
		return mcp.JSONResult(map[string]any{"ok": true, "target_id": created.ID, "tab": created}), nil
	}

	if len(tabs) == 0 {
		return nil, errors.New("no open browser page tabs found")
	}
	idx := intArg(args, "tab_index", 0)
	if wantID := strings.TrimSpace(strArg(args, "target_id", "")); wantID != "" {
		found := -1
		for i, t := range tabs {
			if t.ID == wantID {
				found = i
				break
			}
		}
		if found < 0 {
			return nil, fmt.Errorf("browser tab target_id %q not found (call list_tabs or new_tab)", wantID)
		}
		idx = found
	}
	if idx < 0 || idx >= len(tabs) {
		idx = 0
	}
	if action == "close_tab" {
		base := strings.TrimRight(b.cfgMgr.Get().ChromeDebugURL, "/")
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/json/close/"+tabs[idx].ID, nil)
		resp, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		resp.Body.Close()
		return mcp.JSONResult(map[string]any{"ok": true, "action": "close_tab", "closed_target_id": tabs[idx].ID, "title": tabs[idx].Title}), nil
	}
	sess, err := openCDPSession(ctx, tabs[idx].WebSocketDebuggerURL)
	if err != nil {
		return nil, err
	}
	defer sess.close()

	// Batch macro: execute up to 20 steps over one CDP session in a single MCP round-trip!
	if action == "steps" {
		rawSteps, ok := args["steps"].([]any)
		if !ok || len(rawSteps) == 0 {
			return nil, errors.New("steps array is required for action='steps'")
		}
		if len(rawSteps) > 20 {
			return nil, errors.New("maximum 20 steps allowed per browser_control call")
		}
		stepResults := make([]map[string]any, 0, len(rawSteps))
		var lastShot string
		for i, item := range rawSteps {
			stepObj, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("step %d must be an object", i+1)
			}
			res, shot, err := b.execBrowserStep(ctx, sess, tabs[idx].Title, stepObj)
			if err != nil {
				stepResults = append(stepResults, map[string]any{"step": i + 1, "action": stepObj["action"], "error": err.Error()})
				return mcp.JSONResult(map[string]any{"ok": false, "failed_step": i + 1, "results": stepResults}), nil
			}
			res["step"] = i + 1
			stepResults = append(stepResults, res)
			if shot != "" {
				lastShot = shot
			}
		}
		bJSON, _ := json.MarshalIndent(map[string]any{"ok": true, "target_id": tabs[idx].ID, "completed_steps": len(stepResults), "results": stepResults}, "", "  ")
		items := []mcp.ContentItem{{Type: "text", Text: string(bJSON)}}
		if lastShot != "" {
			imgData, imgMIME := media.CompressImageBase64(lastShot, "image/png")
			items = append(items, mcp.ContentItem{Type: "image", Data: imgData, MimeType: imgMIME})
		}
		return &mcp.ToolResult{Content: items}, nil
	}

	res, shot, err := b.execBrowserStep(ctx, sess, tabs[idx].Title, args)
	if err != nil {
		return nil, err
	}
	if boolArg(args, "screenshot_after", false) && shot == "" {
		time.Sleep(250 * time.Millisecond)
		if s2, sErr := sess.screenshotBase64(boolArg(args, "full_page", false)); sErr == nil {
			shot = s2
			if saveRaw := strArg(args, "save_path", ""); saveRaw != "" {
				if saved, err := b.saveBrowserScreenshot(ctx, shot, saveRaw, tabs[idx].Title); err == nil {
					for k, v := range saved {
						if k != "ok" {
							res[k] = v
						}
					}
				}
			}
		}
	}

	bJSON, _ := json.MarshalIndent(res, "", "  ")
	items := []mcp.ContentItem{{Type: "text", Text: string(bJSON)}}
	if shot != "" {
		imgData, imgMIME := media.CompressImageBase64(shot, "image/png")
		items = append(items, mcp.ContentItem{Type: "image", Data: imgData, MimeType: imgMIME})
	}
	return &mcp.ToolResult{Content: items}, nil
}
