package admin

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"gemini-mcp-hub/internal/media"
	"gemini-mcp-hub/internal/sandbox"
)

//go:embed live.html
var liveHTML []byte

//go:embed ext/*
var extAssetsFS embed.FS

type liveCDPTarget struct {
	ID                   string `json:"id"`
	Title                string `json:"title"`
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func (a *Server) cdpBaseURL() string {
	base := strings.TrimRight(a.cfgMgr.Get().ChromeDebugURL, "/")
	if base == "" {
		base = "http://127.0.0.1:9222"
	}
	return base
}

func (a *Server) fetchLiveCDPTabs(ctx context.Context) []liveCDPTarget {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.cdpBaseURL()+"/json/list", nil)
	if err != nil {
		return nil
	}
	resp, err := (&http.Client{Timeout: 800 * time.Millisecond}).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var raw []liveCDPTarget
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil
	}
	var pages []liveCDPTarget
	for _, t := range raw {
		if t.Type != "page" || t.WebSocketDebuggerURL == "" {
			continue
		}
		u := strings.ToLower(t.URL)
		if strings.Contains(u, "127.0.0.1:28791/live") || strings.Contains(u, "localhost:28791/live") {
			continue
		}
		pages = append(pages, t)
	}
	return pages
}

// -----------------------------------------------------------------------------
// Thread-safe Persistent CDP Multiplexer (supports Page.startScreencast + <5ms input)
// -----------------------------------------------------------------------------

type cdpReply struct {
	result json.RawMessage
	err    error
}

type liveFramePayload struct {
	data    []byte
	mime    string
	w       int
	h       int
	kind    string
	id      string
	title   string
	url     string
	quality string
}

type liveCDPClient struct {
	wsURL string
	conn  *websocket.Conn

	writeMu sync.Mutex
	seq     int

	pendMu  sync.Mutex
	pending map[int]chan cdpReply

	closed atomic.Bool
	doneCh chan struct{}

	frameMu sync.Mutex
	onFrame func(data []byte, mime string, w, h int)
}

func dialLiveCDPClient(ctx context.Context, wsURL string) (*liveCDPClient, error) {
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, _, err := websocket.DefaultDialer.DialContext(tctx, wsURL, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(32 * 1024 * 1024)
	c := &liveCDPClient{
		wsURL:   wsURL,
		conn:    conn,
		pending: make(map[int]chan cdpReply),
		doneCh:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

func (c *liveCDPClient) setFrameHandler(fn func(data []byte, mime string, w, h int)) {
	c.frameMu.Lock()
	c.onFrame = fn
	c.frameMu.Unlock()
}

func (c *liveCDPClient) close() {
	if c == nil {
		return
	}
	if c.closed.CompareAndSwap(false, true) {
		_ = c.conn.Close()
		c.pendMu.Lock()
		for id, ch := range c.pending {
			select {
			case ch <- cdpReply{err: errors.New("cdp connection closed")}:
			default:
			}
			delete(c.pending, id)
		}
		c.pendMu.Unlock()
	}
}

func (c *liveCDPClient) sendAsync(method string, params map[string]any) error {
	if c.closed.Load() {
		return errors.New("cdp closed")
	}
	if params == nil {
		params = map[string]any{}
	}
	c.writeMu.Lock()
	c.seq++
	id := c.seq
	_ = c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	err := c.conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params})
	c.writeMu.Unlock()
	return err
}

func (c *liveCDPClient) call(method string, params map[string]any, timeout time.Duration) (json.RawMessage, error) {
	if c.closed.Load() {
		return nil, errors.New("cdp closed")
	}
	if params == nil {
		params = map[string]any{}
	}
	ch := make(chan cdpReply, 1)

	c.writeMu.Lock()
	c.seq++
	id := c.seq
	c.pendMu.Lock()
	c.pending[id] = ch
	c.pendMu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(timeout))
	err := c.conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params})
	c.writeMu.Unlock()
	if err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, err
	}

	select {
	case rep := <-ch:
		return rep.result, rep.err
	case <-time.After(timeout):
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return nil, fmt.Errorf("cdp %s timeout", method)
	case <-c.doneCh:
		return nil, errors.New("cdp connection closed")
	}
}

func (c *liveCDPClient) readLoop() {
	defer func() {
		close(c.doneCh)
		c.close()
	}()
	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var msg struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue
		}
		if msg.ID > 0 {
			c.pendMu.Lock()
			ch, ok := c.pending[msg.ID]
			if ok {
				delete(c.pending, msg.ID)
			}
			c.pendMu.Unlock()
			if ok {
				if msg.Error != nil {
					ch <- cdpReply{err: errors.New(msg.Error.Message)}
				} else {
					ch <- cdpReply{result: msg.Result}
				}
			}
			continue
		}

		if msg.Method == "Page.screencastFrame" {
			var ev struct {
				Data      string `json:"data"`
				SessionID int    `json:"sessionId"`
				Metadata  struct {
					DeviceWidth  float64 `json:"deviceWidth"`
					DeviceHeight float64 `json:"deviceHeight"`
				} `json:"metadata"`
			}
			if json.Unmarshal(msg.Params, &ev) == nil && ev.Data != "" {
				// Ack immediately so Chrome compositor can keep streaming at 20-30 FPS
				_ = c.sendAsync("Page.screencastFrameAck", map[string]any{"sessionId": ev.SessionID})

				imgBytes, decErr := base64.StdEncoding.DecodeString(ev.Data)
				if decErr == nil && len(imgBytes) > 0 {
					mime := "image/jpeg"
					if len(imgBytes) > 4 && imgBytes[0] == 0x89 && imgBytes[1] == 'P' && imgBytes[2] == 'N' && imgBytes[3] == 'G' {
						mime = "image/png"
					}
					vw := int(ev.Metadata.DeviceWidth)
					vh := int(ev.Metadata.DeviceHeight)
					if vw <= 0 {
						vw = 1280
					}
					if vh <= 0 {
						vh = 900
					}
					c.frameMu.Lock()
					fn := c.onFrame
					c.frameMu.Unlock()
					if fn != nil {
						fn(imgBytes, mime, vw, vh)
					}
				}
			}
		}
	}
}

func (c *liveCDPClient) queryViewport() (int, int) {
	vw, vh := 1280, 900
	if evRaw, err := c.call("Runtime.evaluate", map[string]any{
		"expression":    `({w: window.innerWidth||1280, h: window.innerHeight||900})`,
		"returnByValue": true,
	}, 900*time.Millisecond); err == nil {
		var w struct {
			Result struct {
				Value struct {
					W int `json:"w"`
					H int `json:"h"`
				} `json:"value"`
			} `json:"result"`
		}
		if json.Unmarshal(evRaw, &w) == nil && w.Result.Value.W > 0 && w.Result.Value.H > 0 {
			vw, vh = w.Result.Value.W, w.Result.Value.H
		}
	}
	return vw, vh
}

func (c *liveCDPClient) captureSnapshot(quality string) ([]byte, string, int, int, error) {
	format := "jpeg"
	q := 92
	mime := "image/jpeg"
	switch strings.ToLower(quality) {
	case "lossless", "png":
		format = "png"
		mime = "image/png"
	case "eco":
		q = 80
	}
	params := map[string]any{
		"format":      format,
		"fromSurface": true,
	}
	if format == "jpeg" {
		params["quality"] = q
	}
	raw, err := c.call("Page.captureScreenshot", params, 3*time.Second)
	if err != nil {
		return nil, "", 0, 0, err
	}
	var parsed struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Data == "" {
		return nil, "", 0, 0, errors.New("empty screenshot")
	}
	imgBytes, err := base64.StdEncoding.DecodeString(parsed.Data)
	if err != nil {
		return nil, "", 0, 0, err
	}
	vw, vh := c.queryViewport()
	return imgBytes, mime, vw, vh, nil
}

func (c *liveCDPClient) startScreencast(quality string) error {
	_, _ = c.call("Page.enable", nil, 2*time.Second)
	params := map[string]any{
		"everyNthFrame": 1,
		"maxWidth":      2560,
		"maxHeight":     1600,
	}
	switch strings.ToLower(quality) {
	case "lossless", "png":
		params["format"] = "png"
	case "eco":
		params["format"] = "jpeg"
		params["quality"] = 80
		params["maxWidth"] = 1280
		params["maxHeight"] = 900
		params["everyNthFrame"] = 2
	default: // "hd"
		params["format"] = "jpeg"
		params["quality"] = 92
	}
	_, err := c.call("Page.startScreencast", params, 2*time.Second)
	return err
}

func (c *liveCDPClient) stopScreencast() {
	_ = c.sendAsync("Page.stopScreencast", nil)
}

// -----------------------------------------------------------------------------
// Binary Frame Wire Codec: [4B big-endian metaLen][metaJSON][raw PNG/JPEG bytes]
// -----------------------------------------------------------------------------

func encodeLiveFramePacket(f liveFramePayload) []byte {
	meta, _ := json.Marshal(map[string]any{
		"mime":    f.mime,
		"w":       f.w,
		"h":       f.h,
		"kind":    f.kind,
		"id":      f.id,
		"title":   f.title,
		"url":     f.url,
		"quality": f.quality,
	})
	pkt := make([]byte, 4+len(meta)+len(f.data))
	binary.BigEndian.PutUint32(pkt[:4], uint32(len(meta)))
	copy(pkt[4:4+len(meta)], meta)
	copy(pkt[4+len(meta):], f.data)
	return pkt
}

func encodeRGBAForLive(img *image.RGBA, quality string) ([]byte, string, error) {
	if img == nil {
		return nil, "", errors.New("nil image")
	}
	var buf bytes.Buffer
	switch strings.ToLower(quality) {
	case "lossless", "png":
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, img); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/png", nil
	case "eco":
		scaled := sandbox.DownscaleRGBA(img, 1280)
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 80}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	default: // "hd"
		// Keep crisp native pixels up to 1920px wide, JPEG quality 92 (minimal artifacts, ultra fast)
		scaled := sandbox.DownscaleRGBA(img, 1920)
		if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: 92}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	}
}

// -----------------------------------------------------------------------------
// Source & Target Resolution (supports explicit tab ID or sandbox HWND)
// -----------------------------------------------------------------------------

func (a *Server) resolveLiveSource(ctx context.Context, requested, targetID string) (string, *liveCDPTarget, uintptr) {
	req := strings.ToLower(strings.TrimSpace(requested))
	tid := strings.TrimSpace(targetID)
	tabs := a.fetchLiveCDPTabs(ctx)

	findTab := func(id string) *liveCDPTarget {
		if id != "" {
			for i := range tabs {
				if tabs[i].ID == id {
					return &tabs[i]
				}
			}
		}
		var fallback *liveCDPTarget
		for i := range tabs {
			if fallback == nil {
				fallback = &tabs[i]
			}
			u := strings.ToLower(tabs[i].URL)
			if u != "" && u != "about:blank" {
				return &tabs[i]
			}
		}
		return fallback
	}

	sbWinCount := 0
	var sbWindows []sandbox.WindowInfo
	if a.sandbox != nil {
		if st := a.sandbox.Status(); st != nil {
			if wc, ok := st["windowCount"].(int); ok {
				sbWinCount = wc
			}
			if ws, ok := st["windows"].([]sandbox.WindowInfo); ok {
				sbWindows = ws
			}
		}
	}

	parseSandboxHWND := func(id string) uintptr {
		if id == "" || id == "all" || id == "0" {
			return 0
		}
		v, err := strconv.ParseUint(id, 10, 64)
		if err != nil {
			return 0
		}
		for _, w := range sbWindows {
			if uint64(w.HWND) == v {
				return uintptr(v)
			}
		}
		return 0
	}

	switch req {
	case "browser":
		if tab := findTab(tid); tab != nil {
			return "browser", tab, 0
		}
		return "idle", nil, 0
	case "sandbox":
		if a.sandbox != nil && sbWinCount > 0 {
			return "sandbox", nil, parseSandboxHWND(tid)
		}
		return "idle", nil, 0
	default: // "auto"
		if tid != "" {
			if tab := findTab(tid); tab != nil && tab.ID == tid {
				return "browser", tab, 0
			}
			if h := parseSandboxHWND(tid); h != 0 {
				return "sandbox", nil, h
			}
		}
		if tab := findTab(""); tab != nil && tab.URL != "" && tab.URL != "about:blank" {
			return "browser", tab, 0
		}
		if a.sandbox != nil && sbWinCount > 0 {
			return "sandbox", nil, 0
		}
		if tab := findTab(""); tab != nil {
			return "browser", tab, 0
		}
		return "idle", nil, 0
	}
}

// -----------------------------------------------------------------------------
// Live Page, State & Multi-Task REST APIs
// -----------------------------------------------------------------------------

func (a *Server) handleLivePage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self' chrome-extension: extension: edge-extension: http://127.0.0.1:* http://localhost:*")
	_, _ = w.Write(liveHTML)
}

func (a *Server) handleLiveState(w http.ResponseWriter, r *http.Request) {
	reqSrc := r.URL.Query().Get("source")
	reqID := r.URL.Query().Get("id")
	src, tab, sbHWND := a.resolveLiveSource(r.Context(), reqSrc, reqID)

	tabs := a.fetchLiveCDPTabs(r.Context())
	var sbStatus map[string]any
	if a.sandbox != nil {
		sbStatus = a.sandbox.Status()
	}

	recent := a.log.Recent("ALL", "", 20)
	activity := make([]map[string]any, 0, 5)
	for i := len(recent) - 1; i >= 0 && len(activity) < 5; i-- {
		e := recent[i]
		if e.Component == "tool" || e.Component == "browser" || e.Component == "sandbox" {
			activity = append(activity, map[string]any{
				"time":        e.Time,
				"level":       e.Level,
				"component":   e.Component,
				"msg":         e.Message,
				"duration_ms": e.DurationMs,
			})
		}
	}

	a.liveMu.RLock()
	lw, lh := a.liveW, a.liveH
	a.liveMu.RUnlock()

	out := map[string]any{
		"ok":             true,
		"activeSource":   src,
		"browserActive":  len(tabs) > 0,
		"browserTabs":    len(tabs),
		"sandbox":        sbStatus,
		"sandboxHwnd":    sbHWND,
		"width":          lw,
		"height":         lh,
		"recentActivity": activity,
	}
	if tab != nil {
		out["browserId"] = tab.ID
		out["browserTitle"] = tab.Title
		out["browserUrl"] = tab.URL
	}
	writeJSON(w, out)
}

// handleLiveTasks returns a unified live inventory of ALL concurrent background tasks:
// browser tabs, sandbox desktop windows, background shell/script jobs, persistent terminals, and Antigravity tasks.
func (a *Server) handleLiveTasks(w http.ResponseWriter, r *http.Request) {
	tabs := a.fetchLiveCDPTabs(r.Context())
	tabList := make([]map[string]any, 0, len(tabs))
	for _, t := range tabs {
		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = t.URL
		}
		if title == "" {
			title = "新标签页"
		}
		tabList = append(tabList, map[string]any{
			"id":    t.ID,
			"title": title,
			"url":   t.URL,
		})
	}

	sbWindows := make([]sandbox.WindowInfo, 0)
	if a.sandbox != nil {
		if st := a.sandbox.Status(); st != nil {
			if ws, ok := st["windows"].([]sandbox.WindowInfo); ok {
				sbWindows = ws
			}
		}
	}

	shellJobs := []map[string]any{}
	terminals := []map[string]any{}
	agents := []map[string]any{}
	if a.tasks != nil {
		snap := a.tasks.TaskSnapshot()
		if v, ok := snap["shellJobs"].([]map[string]any); ok {
			shellJobs = v
		}
		if v, ok := snap["terminals"].([]map[string]any); ok {
			terminals = v
		}
		if v, ok := snap["agents"].([]map[string]any); ok {
			agents = v
		}
	}

	runningCount := len(tabList) + len(sbWindows) + len(terminals)
	for _, j := range shellJobs {
		if j["status"] == "running" {
			runningCount++
		}
	}
	for _, ag := range agents {
		if ag["status"] == "running" {
			runningCount++
		}
	}

	recent := a.log.Recent("ALL", "", 24)
	activity := make([]map[string]any, 0, 6)
	for i := len(recent) - 1; i >= 0 && len(activity) < 6; i-- {
		e := recent[i]
		if e.Component == "tool" || e.Component == "browser" || e.Component == "sandbox" || e.Component == "live" {
			activity = append(activity, map[string]any{
				"time":        e.Time,
				"level":       e.Level,
				"component":   e.Component,
				"msg":         e.Message,
				"duration_ms": e.DurationMs,
			})
		}
	}

	writeJSON(w, map[string]any{
		"ok":             true,
		"activeCount":    runningCount,
		"browserTabs":    tabList,
		"sandboxWindows": sbWindows,
		"shellJobs":      shellJobs,
		"terminals":      terminals,
		"agents":         agents,
		"recentActivity": activity,
	})
}

func (a *Server) handleLiveNewTab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	targetURL := strings.TrimSpace(body.URL)
	if targetURL == "" {
		targetURL = "https://www.bing.com"
	} else if !strings.Contains(targetURL, "://") && targetURL != "about:blank" {
		targetURL = "https://" + targetURL
	}
	escapedURL := strings.ReplaceAll(targetURL, " ", "%20")

	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPut, a.cdpBaseURL()+"/json/new?"+escapedURL, nil)
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err == nil {
		defer resp.Body.Close()
		var created liveCDPTarget
		_ = json.NewDecoder(resp.Body).Decode(&created)
		writeJSON(w, map[string]any{"ok": true, "tab": created, "launched": false})
		return
	}

	// No CDP browser running yet — auto-launch Chrome inside isolated sandbox desktop!
	if a.sandbox != nil {
		candidates := []string{
			`C:\Program Files\Google\Chrome\Application\chrome.exe`,
			`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
			filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
			`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		}
		for _, bin := range candidates {
			if bin == "" {
				continue
			}
			if _, serr := os.Stat(bin); serr == nil {
				profileDir := filepath.Join(a.cfgMgr.DataDir(), "browser-profile")
				pid, lerr := a.sandbox.LaunchChrome(bin, profileDir, a.cfgMgr.Get().ChromeDebugPort(), targetURL)
				if lerr != nil {
					http.Error(w, lerr.Error(), http.StatusInternalServerError)
					return
				}
				writeJSON(w, map[string]any{"ok": true, "pid": pid, "launched": true})
				return
			}
		}
	}
	http.Error(w, "background browser is not running: "+err.Error(), http.StatusServiceUnavailable)
}

func (a *Server) handleLiveStopTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Kind string `json:"kind"` // browser_tab, sandbox_window, sandbox_pid, shell_job, terminal, agent
		ID   string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	kind := strings.ToLower(strings.TrimSpace(body.Kind))
	id := strings.TrimSpace(body.ID)

	switch kind {
	case "browser_tab":
		if id == "" {
			http.Error(w, "tab id required", http.StatusBadRequest)
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, a.cdpBaseURL()+"/json/close/"+id, nil)
		resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		resp.Body.Close()
		writeJSON(w, map[string]any{"ok": true, "kind": kind, "id": id})

	case "sandbox_window":
		if a.sandbox == nil {
			http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
			return
		}
		h, err := strconv.ParseUint(id, 10, 64)
		if err != nil || h == 0 {
			http.Error(w, "valid hwnd required", http.StatusBadRequest)
			return
		}
		_, err = a.sandbox.Interact(uintptr(h), "close_window", nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "kind": kind, "id": id})

	case "sandbox_pid":
		if a.sandbox == nil {
			http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
			return
		}
		pid, err := strconv.ParseUint(id, 10, 32)
		if err != nil || pid == 0 {
			http.Error(w, "valid pid required", http.StatusBadRequest)
			return
		}
		if err := a.sandbox.KillPID(uint32(pid)); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "kind": kind, "id": id})

	case "shell_job", "terminal", "agent":
		if a.tasks == nil {
			http.Error(w, "task manager unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := a.tasks.StopTask(kind, id); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "kind": kind, "id": id})

	default:
		http.Error(w, "unknown task kind: "+kind, http.StatusBadRequest)
	}
}

// -----------------------------------------------------------------------------
// Full-Duplex Interactive WebSocket Engine (/api/live/ws)
// -----------------------------------------------------------------------------

var liveWSUpgrader = websocket.Upgrader{
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 512 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		// Outer server middleware already restricts HTTP Host strictly to 127.0.0.1 / localhost.
		return isAllowedAdminOrigin(r)
	},
}

type liveWSCommand struct {
	Type      string  `json:"type"` // switch, quality, pause, mousemove, mousedown, mouseup, dblclick, wheel, keydown, keyup, insertText, key_combo, navigate, back, forward, reload, refresh
	Source    string  `json:"source"`
	ID        string  `json:"id"`
	Quality   string  `json:"quality"`
	Paused    bool    `json:"paused"`
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Button    string  `json:"button"`
	Buttons   int     `json:"buttons"`
	ClickCnt  int     `json:"clickCount"`
	DeltaX    float64 `json:"deltaX"`
	DeltaY    float64 `json:"deltaY"`
	Key       string  `json:"key"`
	Code      string  `json:"code"`
	KeyCode   int     `json:"keyCode"`
	Modifiers int     `json:"modifiers"` // CDP bitmask: Alt=1, Ctrl=2, Meta=4, Shift=8
	Text      string  `json:"text"`
	Combo     string  `json:"combo"`
	URL       string  `json:"url"`
}

func (a *Server) handleLiveWS(w http.ResponseWriter, r *http.Request) {
	ws, err := liveWSUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var (
		stateMu     sync.RWMutex
		reqSource   = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source")))
		reqID       = strings.TrimSpace(r.URL.Query().Get("id"))
		reqQuality  = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("quality")))
		paused      = false
		activeSrc   = "idle"
		activeID    = ""
		activeTitle = ""
		activeURL   = ""
		activeHWND  uintptr
		cdpMu       sync.Mutex
		cdp         *liveCDPClient
		lastInputAt atomic.Int64
		lastFrameAt atomic.Int64
	)
	if reqSource == "" {
		reqSource = "auto"
	}
	if reqQuality == "" {
		reqQuality = "hd"
	}

	var wsWriteMu sync.Mutex
	sendBinary := func(pkt []byte) error {
		wsWriteMu.Lock()
		_ = ws.SetWriteDeadline(time.Now().Add(4 * time.Second))
		err := ws.WriteMessage(websocket.BinaryMessage, pkt)
		wsWriteMu.Unlock()
		return err
	}
	sendJSON := func(v any) error {
		wsWriteMu.Lock()
		_ = ws.SetWriteDeadline(time.Now().Add(3 * time.Second))
		err := ws.WriteJSON(v)
		wsWriteMu.Unlock()
		return err
	}

	// Single-slot latest-frame mailbox (never piles up stale frames!)
	frameCh := make(chan liveFramePayload, 1)
	pushFrame := func(f liveFramePayload) {
		lastFrameAt.Store(time.Now().UnixMilli())
		a.liveMu.Lock()
		a.liveW, a.liveH = f.w, f.h
		a.liveMu.Unlock()
		select {
		case frameCh <- f:
		default:
			select {
			case <-frameCh:
			default:
			}
			select {
			case frameCh <- f:
			default:
			}
		}
	}

	pokeCh := make(chan struct{}, 1)
	poke := func() {
		select {
		case pokeCh <- struct{}{}:
		default:
		}
	}

	// Writer goroutine pushes latest encoded frames immediately over WS
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case f := <-frameCh:
				if err := sendBinary(encodeLiveFramePacket(f)); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	closeCDP := func() {
		cdpMu.Lock()
		c := cdp
		cdp = nil
		cdpMu.Unlock()
		if c != nil {
			c.stopScreencast()
			c.close()
		}
	}
	defer closeCDP()

	// Helper to dispatch input over active persistent CDP or Sandbox
	handleInput := func(cmd liveWSCommand) {
		lastInputAt.Store(time.Now().UnixMilli())
		stateMu.RLock()
		src := activeSrc
		hwnd := activeHWND
		stateMu.RUnlock()

		switch src {
		case "browser":
			cdpMu.Lock()
			c := cdp
			cdpMu.Unlock()
			if c == nil {
				return
			}
			switch cmd.Type {
			case "mousemove":
				p := map[string]any{"type": "mouseMoved", "x": cmd.X, "y": cmd.Y, "modifiers": cmd.Modifiers}
				if cmd.Buttons > 0 {
					p["buttons"] = cmd.Buttons
				}
				_ = c.sendAsync("Input.dispatchMouseEvent", p)
			case "mousedown":
				btn := cmd.Button
				if btn == "" {
					btn = "left"
				}
				cnt := cmd.ClickCnt
				if cnt <= 0 {
					cnt = 1
				}
				_ = c.sendAsync("Input.dispatchMouseEvent", map[string]any{
					"type": "mousePressed", "x": cmd.X, "y": cmd.Y,
					"button": btn, "buttons": cmd.Buttons, "clickCount": cnt, "modifiers": cmd.Modifiers,
				})
			case "mouseup":
				btn := cmd.Button
				if btn == "" {
					btn = "left"
				}
				cnt := cmd.ClickCnt
				if cnt <= 0 {
					cnt = 1
				}
				_ = c.sendAsync("Input.dispatchMouseEvent", map[string]any{
					"type": "mouseReleased", "x": cmd.X, "y": cmd.Y,
					"button": btn, "buttons": cmd.Buttons, "clickCount": cnt, "modifiers": cmd.Modifiers,
				})
			case "wheel":
				_ = c.sendAsync("Input.dispatchMouseEvent", map[string]any{
					"type": "mouseWheel", "x": cmd.X, "y": cmd.Y,
					"deltaX": cmd.DeltaX, "deltaY": cmd.DeltaY, "modifiers": cmd.Modifiers,
				})
			case "insertText":
				if cmd.Text != "" {
					dispatchSmartTextToCDP(c, cmd.Text)
				}
			case "keydown":
				vk := cmd.KeyCode
				if vk == 0 {
					vk = lookupKeyVK(cmd.Key)
				}
				// For printable single characters (e.g. '@', '/', 'a', '1') without Ctrl/Alt/Meta:
				// dispatch Chromium's full keyDown event WITH text so sites listening to keydown/beforeinput/input/keyup
				// (like @-mention popups in Gemini, GitHub, Notion, Slack, Quill/ProseMirror) trigger 100% natively!
				if (cmd.Modifiers&7) == 0 && len([]rune(cmd.Text)) == 1 {
					dispatchCharKeyDownCDP(c, cmd.Key, cmd.Code, vk, cmd.Modifiers, cmd.Text)
				} else {
					p := map[string]any{
						"type":                  "rawKeyDown",
						"key":                   cmd.Key,
						"code":                  cmd.Code,
						"windowsVirtualKeyCode": vk,
						"nativeVirtualKeyCode":  vk,
						"modifiers":             cmd.Modifiers,
					}
					// Reliable editing commands for Ctrl+A/C/X/Z/Y in background/headless Chrome
					if (cmd.Modifiers & 2) != 0 {
						switch strings.ToLower(cmd.Key) {
						case "a":
							p["commands"] = []string{"selectAll"}
						case "c":
							p["commands"] = []string{"copy"}
						case "x":
							p["commands"] = []string{"cut"}
						case "z":
							p["commands"] = []string{"undo"}
						case "y":
							p["commands"] = []string{"redo"}
						}
					}
					_ = c.sendAsync("Input.dispatchKeyEvent", p)
					if cmd.Key == "Enter" {
						_ = c.sendAsync("Input.dispatchKeyEvent", map[string]any{"type": "char", "text": "\r", "modifiers": cmd.Modifiers})
					}
				}
			case "keyup":
				vk := cmd.KeyCode
				if vk == 0 {
					vk = lookupKeyVK(cmd.Key)
				}
				_ = c.sendAsync("Input.dispatchKeyEvent", map[string]any{
					"type":                  "keyUp",
					"key":                   cmd.Key,
					"code":                  cmd.Code,
					"windowsVirtualKeyCode": vk,
					"nativeVirtualKeyCode":  vk,
					"modifiers":             cmd.Modifiers,
				})
			case "navigate":
				u := strings.TrimSpace(cmd.URL)
				if u != "" {
					if !strings.Contains(u, "://") && u != "about:blank" {
						u = "https://" + u
					}
					_ = c.sendAsync("Page.navigate", map[string]any{"url": u})
				}
			case "back":
				_ = c.sendAsync("Runtime.evaluate", map[string]any{"expression": "history.back()"})
			case "forward":
				_ = c.sendAsync("Runtime.evaluate", map[string]any{"expression": "history.forward()"})
			case "reload":
				_ = c.sendAsync("Page.reload", nil)
			}

			// Safety fallback: if Chrome screencast doesn't emit a frame within 95ms after input, capture 1 frame
			before := lastFrameAt.Load()
			go func(client *liveCDPClient, prev int64) {
				time.Sleep(95 * time.Millisecond)
				if ctx.Err() != nil || lastFrameAt.Load() != prev {
					return
				}
				stateMu.RLock()
				q := reqQuality
				id, title, u := activeID, activeTitle, activeURL
				stateMu.RUnlock()
				if imgBytes, mime, vw, vh, err := client.captureSnapshot(q); err == nil && len(imgBytes) > 0 {
					pushFrame(liveFramePayload{data: imgBytes, mime: mime, w: vw, h: vh, kind: "browser", id: id, title: title, url: u, quality: q})
				}
			}(c, before)

		case "sandbox":
			if a.sandbox == nil {
				return
			}
			rel := hwnd != 0
			switch cmd.Type {
			case "mousemove":
				btn := ""
				if (cmd.Buttons & 1) != 0 {
					btn = "left"
				}
				_, _ = a.sandbox.Interact(hwnd, "mouse_move", map[string]any{"x": int(cmd.X), "y": int(cmd.Y), "button": btn, "relative": rel})
			case "mousedown":
				_, _ = a.sandbox.Interact(hwnd, "mouse_down", map[string]any{"x": int(cmd.X), "y": int(cmd.Y), "button": cmd.Button, "relative": rel})
			case "mouseup":
				_, _ = a.sandbox.Interact(hwnd, "mouse_up", map[string]any{"x": int(cmd.X), "y": int(cmd.Y), "button": cmd.Button, "relative": rel})
			case "dblclick":
				_, _ = a.sandbox.Interact(hwnd, "double_click", map[string]any{"x": int(cmd.X), "y": int(cmd.Y), "relative": rel})
			case "wheel":
				_, _ = a.sandbox.Interact(hwnd, "wheel", map[string]any{"x": int(cmd.X), "y": int(cmd.Y), "delta_y": int(cmd.DeltaY), "relative": rel})
			case "insertText":
				if cmd.Text != "" {
					_, _ = a.sandbox.Interact(hwnd, "type_text", map[string]any{"text": cmd.Text})
				}
			case "key_combo":
				_, _ = a.sandbox.Interact(hwnd, "key_combo", map[string]any{"combo": cmd.Combo})
			case "keydown":
				if (cmd.Modifiers & 2) != 0 {
					_, _ = a.sandbox.Interact(hwnd, "key_combo", map[string]any{"combo": "ctrl+" + strings.ToLower(cmd.Key)})
				} else if len([]rune(cmd.Text)) == 1 && (cmd.Modifiers&7) == 0 {
					_, _ = a.sandbox.Interact(hwnd, "type_text", map[string]any{"text": cmd.Text})
				} else {
					_, _ = a.sandbox.Interact(hwnd, "key", map[string]any{"key": normalizeSandboxKey(cmd.Key)})
				}
			}
			poke()
		}
	}

	// Reader goroutine handles client commands & inputs concurrently
	go func() {
		defer cancel()
		for {
			_, raw, err := ws.ReadMessage()
			if err != nil {
				return
			}
			var cmd liveWSCommand
			if json.Unmarshal(raw, &cmd) != nil {
				continue
			}
			switch cmd.Type {
			case "switch":
				stateMu.Lock()
				if cmd.Source != "" {
					reqSource = strings.ToLower(strings.TrimSpace(cmd.Source))
				}
				reqID = strings.TrimSpace(cmd.ID)
				stateMu.Unlock()
				poke()
			case "quality":
				stateMu.Lock()
				if cmd.Quality != "" {
					reqQuality = strings.ToLower(strings.TrimSpace(cmd.Quality))
				}
				stateMu.Unlock()
				// Restart CDP screencast if running so new quality takes effect immediately
				closeCDP()
				poke()
			case "pause":
				stateMu.Lock()
				paused = cmd.Paused
				stateMu.Unlock()
				if cmd.Paused {
					closeCDP()
				} else {
					poke()
				}
			case "refresh":
				poke()
			default:
				handleInput(cmd)
			}
		}
	}()

	// Main supervisor loop: manages CDP screencast attachment & sandbox high-speed capture
	var (
		curWSURL      string
		curQuality    string
		lastSBHash    uint64
		lastSBHWND    uintptr
		lastStatusKey string
	)

	for {
		if ctx.Err() != nil {
			return
		}

		stateMu.RLock()
		srcReq := reqSource
		idReq := reqID
		qReq := reqQuality
		isPaused := paused
		stateMu.RUnlock()

		if isPaused {
			select {
			case <-ctx.Done():
				return
			case <-pokeCh:
			case <-time.After(400 * time.Millisecond):
			}
			continue
		}

		src, tab, sbHWND := a.resolveLiveSource(ctx, srcReq, idReq)

		stateMu.Lock()
		activeSrc = src
		activeHWND = sbHWND
		if tab != nil {
			activeID = tab.ID
			activeTitle = tab.Title
			activeURL = tab.URL
		} else if src == "sandbox" {
			if sbHWND != 0 {
				activeID = strconv.FormatUint(uint64(sbHWND), 10)
			} else {
				activeID = "all"
			}
			activeTitle = "隔离桌面"
			activeURL = ""
		} else {
			activeID = ""
			activeTitle = ""
			activeURL = ""
		}
		curID, curTitle, curURL := activeID, activeTitle, activeURL
		stateMu.Unlock()

		statusKey := fmt.Sprintf("%s|%s|%s|%s", src, curID, curURL, qReq)
		if statusKey != lastStatusKey {
			lastStatusKey = statusKey
			_ = sendJSON(map[string]any{
				"type":    "status",
				"source":  src,
				"id":      curID,
				"title":   curTitle,
				"url":     curURL,
				"quality": qReq,
			})
		}

		switch src {
		case "browser":
			lastSBHash = 0
			cdpMu.Lock()
			c := cdp
			cdpMu.Unlock()

			needDial := c == nil || c.closed.Load() || curWSURL != tab.WebSocketDebuggerURL || curQuality != qReq
			if needDial {
				closeCDP()
				nc, derr := dialLiveCDPClient(ctx, tab.WebSocketDebuggerURL)
				if derr == nil {
					curWSURL = tab.WebSocketDebuggerURL
					curQuality = qReq
					tabID, tabTitle, tabURL, qSnap := tab.ID, tab.Title, tab.URL, qReq
					nc.setFrameHandler(func(data []byte, mime string, vw, vh int) {
						stateMu.RLock()
						lt, lu := activeTitle, activeURL
						stateMu.RUnlock()
						if lt == "" {
							lt = tabTitle
						}
						if lu == "" {
							lu = tabURL
						}
						pushFrame(liveFramePayload{
							data: data, mime: mime, w: vw, h: vh,
							kind: "browser", id: tabID, title: lt, url: lu, quality: qSnap,
						})
					})
					cdpMu.Lock()
					cdp = nc
					cdpMu.Unlock()

					// Push 1 crisp immediate snapshot so static pages show in <40ms, then stream via Screencast!
					if imgBytes, mime, vw, vh, sErr := nc.captureSnapshot(qReq); sErr == nil && len(imgBytes) > 0 {
						pushFrame(liveFramePayload{
							data: imgBytes, mime: mime, w: vw, h: vh,
							kind: "browser", id: tabID, title: tabTitle, url: tabURL, quality: qReq,
						})
					}
					_ = nc.startScreencast(qReq)
				}
			}

			// While CDP screencast is running natively, supervisor only checks tab changes every 750ms (0% CPU!)
			select {
			case <-ctx.Done():
				return
			case <-pokeCh:
				// If user explicitly requested refresh or switched target/quality, re-evaluate immediately
				cdpMu.Lock()
				c2 := cdp
				cdpMu.Unlock()
				if c2 != nil && !c2.closed.Load() && curWSURL == tab.WebSocketDebuggerURL && curQuality == qReq {
					if imgBytes, mime, vw, vh, sErr := c2.captureSnapshot(qReq); sErr == nil && len(imgBytes) > 0 {
						pushFrame(liveFramePayload{
							data: imgBytes, mime: mime, w: vw, h: vh,
							kind: "browser", id: curID, title: curTitle, url: curURL, quality: qReq,
						})
					}
				}
			case <-time.After(750 * time.Millisecond):
			}

		case "sandbox":
			closeCDP()
			curWSURL = ""
			if sbHWND != lastSBHWND || curQuality != qReq {
				lastSBHash = 0
				lastSBHWND = sbHWND
				curQuality = qReq
			}
			t0 := time.Now()
			if a.sandbox != nil {
				img, origW, origH, hash, cerr := a.sandbox.CaptureCanvasRGBA(sbHWND)
				if cerr == nil && img != nil && (hash != lastSBHash || lastSBHash == 0) {
					lastSBHash = hash
					if encBytes, mime, eErr := encodeRGBAForLive(img, qReq); eErr == nil && len(encBytes) > 0 {
						pushFrame(liveFramePayload{
							data: encBytes, mime: mime, w: origW, h: origH,
							kind: "sandbox", id: curID, title: curTitle, quality: qReq,
						})
					}
				}
			}

			// Adaptive framerate: ~18 FPS burst right after input or visual motion, 3.5 FPS low-CPU check when static
			recentlyInteracted := time.Since(time.UnixMilli(lastInputAt.Load())) < 1800*time.Millisecond
			recentlyChanged := time.Since(time.UnixMilli(lastFrameAt.Load())) < 1200*time.Millisecond
			targetInterval := 280 * time.Millisecond
			if recentlyInteracted || recentlyChanged {
				targetInterval = 55 * time.Millisecond
			}
			wait := targetInterval - time.Since(t0)
			if wait < 20*time.Millisecond {
				wait = 20 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return
			case <-pokeCh:
				lastSBHash = 0 // Force fresh capture on explicit poke/input
			case <-time.After(wait):
			}

		default:
			closeCDP()
			curWSURL = ""
			lastSBHash = 0
			select {
			case <-ctx.Done():
				return
			case <-pokeCh:
			case <-time.After(700 * time.Millisecond):
			}
		}
	}
}

type asciiKeySpec struct {
	vk         int
	code       string
	unmodified string
	shift      bool
}

var asciiSymbolSpecs = map[rune]asciiKeySpec{
	'!': {49, "Digit1", "1", true}, '@': {50, "Digit2", "2", true}, '#': {51, "Digit3", "3", true},
	'$': {52, "Digit4", "4", true}, '%': {53, "Digit5", "5", true}, '^': {54, "Digit6", "6", true},
	'&': {55, "Digit7", "7", true}, '*': {56, "Digit8", "8", true}, '(': {57, "Digit9", "9", true},
	')': {48, "Digit0", "0", true}, '-': {189, "Minus", "-", false}, '_': {189, "Minus", "-", true},
	'=': {187, "Equal", "=", false}, '+': {187, "Equal", "=", true}, '[': {219, "BracketLeft", "[", false},
	'{': {219, "BracketLeft", "[", true}, ']': {221, "BracketRight", "]", false}, '}': {221, "BracketRight", "]", true},
	'\\': {220, "Backslash", "\\", false}, '|': {220, "Backslash", "\\", true}, ';': {186, "Semicolon", ";", false},
	':': {186, "Semicolon", ";", true}, '\'': {222, "Quote", "'", false}, '"': {222, "Quote", "'", true},
	',': {188, "Comma", ",", false}, '<': {188, "Comma", ",", true}, '.': {190, "Period", ".", false},
	'>': {190, "Period", ".", true}, '/': {191, "Slash", "/", false}, '?': {191, "Slash", "/", true},
	'`': {192, "Backquote", "`", false}, '~': {192, "Backquote", "`", true}, ' ': {32, "Space", " ", false},
}

func lookupASCIIKeySpec(r rune) (asciiKeySpec, bool) {
	if r >= 'a' && r <= 'z' {
		up := int(r - 'a' + 'A')
		return asciiKeySpec{vk: up, code: "Key" + string(rune(up)), unmodified: string(r)}, true
	}
	if r >= 'A' && r <= 'Z' {
		low := rune(r - 'A' + 'a')
		return asciiKeySpec{vk: int(r), code: "Key" + string(r), unmodified: string(low), shift: true}, true
	}
	if r >= '0' && r <= '9' {
		return asciiKeySpec{vk: int(r), code: "Digit" + string(r), unmodified: string(r)}, true
	}
	spec, ok := asciiSymbolSpecs[r]
	return spec, ok
}

func dispatchCharKeyDownCDP(c *liveCDPClient, key, code string, vk, mods int, text string) {
	runes := []rune(text)
	unmod := text
	if len(runes) == 1 {
		if spec, ok := lookupASCIIKeySpec(runes[0]); ok {
			if vk == 0 {
				vk = spec.vk
			}
			if code == "" {
				code = spec.code
			}
			unmod = spec.unmodified
			if spec.shift {
				mods |= 8
			}
		}
	}
	_ = c.sendAsync("Input.dispatchKeyEvent", map[string]any{
		"type":                  "keyDown",
		"key":                   key,
		"code":                  code,
		"windowsVirtualKeyCode": vk,
		"nativeVirtualKeyCode":  vk,
		"text":                  text,
		"unmodifiedText":        unmod,
		"modifiers":             mods,
	})
}

// dispatchSmartTextToCDP dispatches real keyDown+keyUp for ASCII trigger chars (like '@', '/', '#')
// and short ASCII strings so @-mention / slash-command dropdowns always pop up natively, while
// delegating Chinese / Unicode or long pasted text cleanly to Input.insertText.
func dispatchSmartTextToCDP(c *liveCDPClient, text string) {
	runes := []rune(text)
	if len(runes) == 0 {
		return
	}
	// If single ASCII printable char (e.g. IME emitted '@' or user sent '@' from quick bar), fire full keyDown+keyUp
	allASCII := len(runes) <= 12
	if allASCII {
		for _, r := range runes {
			if r < 0x20 || r > 0x7E {
				allASCII = false
				break
			}
		}
	}
	if allASCII {
		for _, r := range runes {
			s := string(r)
			spec, ok := lookupASCIIKeySpec(r)
			mods := 0
			vk := 0
			code := ""
			if ok {
				vk = spec.vk
				code = spec.code
				if spec.shift {
					mods = 8
				}
			}
			dispatchCharKeyDownCDP(c, s, code, vk, mods, s)
			_ = c.sendAsync("Input.dispatchKeyEvent", map[string]any{
				"type":                  "keyUp",
				"key":                   s,
				"code":                  code,
				"windowsVirtualKeyCode": vk,
				"nativeVirtualKeyCode":  vk,
				"modifiers":             mods,
			})
		}
		return
	}
	// Even if text starts with '@' or '/' followed by Chinese/long text, fire real keyDown+keyUp for the leading trigger char first
	if runes[0] == '@' || runes[0] == '/' || runes[0] == '#' {
		dispatchSmartTextToCDP(c, string(runes[0]))
		if len(runes) > 1 {
			_ = c.sendAsync("Input.insertText", map[string]any{"text": string(runes[1:])})
		}
		return
	}
	_ = c.sendAsync("Input.insertText", map[string]any{"text": text})
}

func lookupKeyVK(k string) int {
	runes := []rune(k)
	if len(runes) == 1 {
		if spec, ok := lookupASCIIKeySpec(runes[0]); ok {
			return spec.vk
		}
	}
	table := map[string]int{
		"Enter": 13, "Backspace": 8, "Tab": 9, "Escape": 27, " ": 32,
		"ArrowLeft": 37, "ArrowUp": 38, "ArrowRight": 39, "ArrowDown": 40,
		"Delete": 46, "Home": 36, "End": 35, "PageUp": 33, "PageDown": 34,
		"F1": 112, "F2": 113, "F3": 114, "F4": 115, "F5": 116, "F12": 123,
	}
	return table[k]
}

func normalizeSandboxKey(k string) string {
	switch k {
	case "ArrowUp":
		return "up"
	case "ArrowDown":
		return "down"
	case "ArrowLeft":
		return "left"
	case "ArrowRight":
		return "right"
	case " ":
		return "space"
	default:
		return strings.ToLower(k)
	}
}

// -----------------------------------------------------------------------------
// Backwards-compatible HTTP Snapshot / MJPEG / Input / Emergency Stop Endpoints
// -----------------------------------------------------------------------------

func (a *Server) handleLiveFrame(w http.ResponseWriter, r *http.Request) {
	src, tab, sbHWND := a.resolveLiveSource(r.Context(), r.URL.Query().Get("source"), r.URL.Query().Get("id"))
	quality := r.URL.Query().Get("quality")
	if quality == "" {
		quality = "hd"
	}
	var (
		data []byte
		mime string
		cw   int
		ch   int
		err  error
	)
	switch src {
	case "browser":
		conn, derr := dialLiveCDPClient(r.Context(), tab.WebSocketDebuggerURL)
		if derr != nil {
			http.Error(w, derr.Error(), http.StatusServiceUnavailable)
			return
		}
		defer conn.close()
		data, mime, cw, ch, err = conn.captureSnapshot(quality)
	case "sandbox":
		if a.sandbox == nil {
			http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
			return
		}
		var img *image.RGBA
		img, cw, ch, _, err = a.sandbox.CaptureCanvasRGBA(sbHWND)
		if err == nil {
			data, mime, err = encodeRGBAForLive(img, quality)
		}
	default:
		http.Error(w, "no active background browser or sandbox desktop", http.StatusNoContent)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.liveMu.Lock()
	a.liveW, a.liveH = cw, ch
	a.liveMu.Unlock()

	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Live-Source", src)
	w.Header().Set("X-Live-Width", fmt.Sprint(cw))
	w.Header().Set("X-Live-Height", fmt.Sprint(ch))
	_, _ = w.Write(data)
}

func (a *Server) handleLiveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	reqSrc := r.URL.Query().Get("source")
	reqID := r.URL.Query().Get("id")
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=gmhframe")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ctx := r.Context()
	var cdp *liveCDPClient
	defer func() {
		if cdp != nil {
			cdp.close()
		}
	}()

	writeFrame := func(jpg []byte) bool {
		hdr := fmt.Sprintf("--gmhframe\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(jpg))
		if _, err := w.Write([]byte(hdr)); err != nil {
			return false
		}
		if _, err := w.Write(jpg); err != nil {
			return false
		}
		if _, err := w.Write([]byte("\r\n")); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	for {
		if ctx.Err() != nil {
			return
		}
		t0 := time.Now()
		src, tab, sbHWND := a.resolveLiveSource(ctx, reqSrc, reqID)

		var (
			jpg []byte
			cw  int
			ch  int
			err error
		)
		switch src {
		case "browser":
			if cdp == nil || cdp.closed.Load() || cdp.wsURL != tab.WebSocketDebuggerURL {
				if cdp != nil {
					cdp.close()
					cdp = nil
				}
				cdp, err = dialLiveCDPClient(ctx, tab.WebSocketDebuggerURL)
			}
			if err == nil && cdp != nil {
				jpg, _, cw, ch, err = cdp.captureSnapshot("hd")
				if err != nil {
					cdp.close()
					cdp = nil
				}
			}
		case "sandbox":
			if cdp != nil {
				cdp.close()
				cdp = nil
			}
			if a.sandbox != nil {
				var img *image.RGBA
				img, cw, ch, _, err = a.sandbox.CaptureCanvasRGBA(sbHWND)
				if err == nil {
					jpg, _, err = encodeRGBAForLive(img, "hd")
				}
			}
		default:
			if cdp != nil {
				cdp.close()
				cdp = nil
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(750 * time.Millisecond):
			}
			continue
		}

		if err == nil && len(jpg) > 0 {
			a.liveMu.Lock()
			a.liveW, a.liveH = cw, ch
			a.liveMu.Unlock()
			if !writeFrame(jpg) {
				return
			}
		}

		wait := 160*time.Millisecond - time.Since(t0)
		if wait < 35*time.Millisecond {
			wait = 35 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (a *Server) handleLiveInput(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Source string  `json:"source"`
		ID     string  `json:"id"`
		Action string  `json:"action"`
		X      float64 `json:"x"`
		Y      float64 `json:"y"`
		DeltaY float64 `json:"deltaY"`
		Text   string  `json:"text"`
		Key    string  `json:"key"`
		URL    string  `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	src, tab, sbHWND := a.resolveLiveSource(r.Context(), body.Source, body.ID)
	switch src {
	case "browser":
		conn, err := dialLiveCDPClient(r.Context(), tab.WebSocketDebuggerURL)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		defer conn.close()
		switch strings.ToLower(body.Action) {
		case "click":
			_, _ = conn.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": body.X, "y": body.Y}, 2*time.Second)
			_, _ = conn.call("Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": body.X, "y": body.Y, "button": "left", "clickCount": 1}, 2*time.Second)
			_, _ = conn.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": body.X, "y": body.Y, "button": "left", "clickCount": 1}, 2*time.Second)
		case "scroll":
			_, _ = conn.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": body.X, "y": body.Y, "deltaX": 0, "deltaY": body.DeltaY}, 2*time.Second)
		case "type":
			if body.Text != "" {
				_, _ = conn.call("Input.insertText", map[string]any{"text": body.Text}, 2*time.Second)
			}
		case "key":
			vk := lookupKeyVK(body.Key)
			_, _ = conn.call("Input.dispatchKeyEvent", map[string]any{"type": "rawKeyDown", "key": body.Key, "windowsVirtualKeyCode": vk}, 2*time.Second)
			if body.Key == "Enter" {
				_, _ = conn.call("Input.dispatchKeyEvent", map[string]any{"type": "char", "text": "\r"}, 2*time.Second)
			}
			_, _ = conn.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": body.Key, "windowsVirtualKeyCode": vk}, 2*time.Second)
		case "navigate":
			u := strings.TrimSpace(body.URL)
			if u != "" {
				if !strings.Contains(u, "://") {
					u = "https://" + u
				}
				_, _ = conn.call("Page.navigate", map[string]any{"url": u}, 5*time.Second)
			}
		case "back":
			_, _ = conn.call("Runtime.evaluate", map[string]any{"expression": "history.back()"}, 2*time.Second)
		case "reload":
			_, _ = conn.call("Page.reload", nil, 3*time.Second)
		}
		writeJSON(w, map[string]any{"ok": true, "source": "browser", "action": body.Action})

	case "sandbox":
		if a.sandbox == nil {
			http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
			return
		}
		var err error
		rel := sbHWND != 0
		switch strings.ToLower(body.Action) {
		case "click":
			_, err = a.sandbox.Interact(sbHWND, "click", map[string]any{"x": int(body.X), "y": int(body.Y), "relative": rel})
		case "type":
			_, err = a.sandbox.Interact(sbHWND, "type_text", map[string]any{"text": body.Text})
		case "key":
			_, err = a.sandbox.Interact(sbHWND, "key", map[string]any{"key": normalizeSandboxKey(body.Key)})
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "source": "sandbox", "action": body.Action})

	default:
		http.Error(w, "no active computer-use session", http.StatusConflict)
	}
}

func (a *Server) handleLiveStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	closedBrowser := false
	if resp, err := (&http.Client{Timeout: 1200 * time.Millisecond}).Get(a.cdpBaseURL() + "/json/version"); err == nil {
		var ver struct {
			WS string `json:"webSocketDebuggerUrl"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&ver)
		resp.Body.Close()
		if ver.WS != "" {
			if c, cerr := dialLiveCDPClient(r.Context(), ver.WS); cerr == nil {
				_, _ = c.call("Browser.close", nil, 2*time.Second)
				c.close()
				closedBrowser = true
			}
		}
	}
	killed := 0
	if a.sandbox != nil {
		killed = a.sandbox.CloseAll()
	}
	a.log.Warn("live", "Emergency stop triggered from Live Monitor", map[string]any{
		"closedBrowser": closedBrowser,
		"killedSandbox": killed,
	})
	writeJSON(w, map[string]any{"ok": true, "closedBrowser": closedBrowser, "killedSandbox": killed})
}

// -----------------------------------------------------------------------------
// Embedded Chrome / Edge MV3 Extension Extractor (Workspace Sidebar + Live Panel)
// -----------------------------------------------------------------------------

// EnsureChromeExtension extracts the embedded Chrome/Edge MV3 extension into <dataDir>/chrome-extension.
func (a *Server) EnsureChromeExtension() (string, error) {
	extDir := filepath.Join(a.cfgMgr.DataDir(), "chrome-extension")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		return "", err
	}
	entries, err := extAssetsFS.ReadDir("ext")
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		data, err := extAssetsFS.ReadFile("ext/" + ent.Name())
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(extDir, ent.Name()), data, 0o644); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(extDir, "icon.png"), geminiChanPNG, 0o644); err != nil {
		return "", err
	}
	return extDir, nil
}

func (a *Server) handleOpenExtensionDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	extDir, err := a.EnsureChromeExtension()
	if err != nil {
		http.Error(w, "failed to extract chrome-extension: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if err := media.OpenLocalFile(extDir, false); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "path": extDir})
}
