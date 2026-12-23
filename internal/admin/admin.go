package admin

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
	"gemini-mcp-hub/internal/sandbox"
	"gemini-mcp-hub/internal/security"
	"gemini-mcp-hub/internal/tray"
	"gemini-mcp-hub/internal/tunnel"
)

//go:embed ui.html
var adminHTML []byte

//go:embed gemini-chan.png
var geminiChanPNG []byte

type TaskProvider interface {
	TaskSnapshot() map[string]any
	StopTask(kind, id string) error
}

type WorkflowUIProvider interface {
	WorkflowSnapshot() map[string]any
	ClearWorkflowProgress()
	AnswerWorkflowChoiceJSON(id string, rawAnswers []byte, note string, cancelled bool) (bool, string)
}

type Server struct {
	cfgMgr      *config.Manager
	log         *logger.Logger
	guard       *security.Guard
	mcpSrv      *mcp.Server
	tun         *tunnel.Client
	media       *media.Store
	sandbox     *sandbox.Manager
	tasks       TaskProvider
	workflowUI  WorkflowUIProvider
	projects    *projectStore
	customTools *customToolStore
	startTime   time.Time
	autostartOn atomic.Bool
	liveMu      sync.RWMutex
	liveW       int
	liveH       int
}

func (a *Server) SetTaskProvider(tp TaskProvider) {
	a.tasks = tp
}

func (a *Server) SetWorkflowUIProvider(wp WorkflowUIProvider) {
	a.workflowUI = wp
}

func New(cfgMgr *config.Manager, log *logger.Logger, guard *security.Guard, mcpSrv *mcp.Server, tun *tunnel.Client, mediaStore *media.Store, sandboxMgr *sandbox.Manager) *Server {
	s := &Server{
		cfgMgr:    cfgMgr,
		log:       log,
		guard:     guard,
		mcpSrv:    mcpSrv,
		tun:       tun,
		media:     mediaStore,
		sandbox:     sandboxMgr,
		projects:    newProjectStore(cfgMgr.DataDir()),
		customTools: newCustomToolStore(cfgMgr.DataDir()),
		startTime:   time.Now(),
	}
	s.registerAllCustomTools()
	go func() {
		s.autostartOn.Store(IsAutostartEnabled())
		if _, err := os.Stat(filepath.Join(cfgMgr.DataDir(), "chrome-extension")); err == nil {
			_, _ = s.EnsureChromeExtension()
		}
	}()
	return s
}

func (a *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", a.handleUI)
	mux.HandleFunc("/assets/gemini-chan.png", a.handleAvatar)
	mux.HandleFunc("/favicon.ico", a.handleAvatar)
	mux.HandleFunc("/api/status", a.handleStatus)
	mux.HandleFunc("/api/tools", a.handleTools)
	mux.HandleFunc("/api/tools/toggle", a.handleToolToggle)
	mux.HandleFunc("/api/tools/preset", a.handleToolPreset)
	mux.HandleFunc("/api/tools/custom/save", a.handleCustomToolSave)
	mux.HandleFunc("/api/tools/custom/delete", a.handleCustomToolDelete)
	mux.HandleFunc("/api/tools/custom/test", a.handleCustomToolTest)
	mux.HandleFunc("/api/logs", a.handleLogs)
	mux.HandleFunc("/api/logs/download", a.handleDownloadLogs)
	mux.HandleFunc("/api/checkpoints", a.handleCheckpoints)
	mux.HandleFunc("/api/restore", a.handleRestore)
	mux.HandleFunc("/api/policy", a.handlePolicy)
	mux.HandleFunc("/api/roots", a.handleRoots)
	mux.HandleFunc("/api/rotate-secret", a.handleRotateSecret)
	mux.HandleFunc("/api/endpoint", a.handleEndpoint)
	mux.HandleFunc("/api/relay", a.handleRelay)
	mux.HandleFunc("/api/vision", a.handleVisionConfig)
	mux.HandleFunc("/api/autostart", a.handleAutostart)
	mux.HandleFunc("/api/media", a.handleMediaList)
	mux.HandleFunc("/api/media/open", a.handleMediaOpen)
	mux.HandleFunc("/api/media/delete", a.handleMediaDelete)
	mux.HandleFunc("/api/media/delete-batch", a.handleMediaDeleteBatch)
	mux.HandleFunc("/api/media/prune-missing", a.handleMediaPruneMissing)
	mux.HandleFunc("/api/sandbox/status", a.handleSandboxStatus)
	mux.HandleFunc("/api/sandbox/frame", a.handleSandboxFrame)
	mux.HandleFunc("/api/sandbox/launch-browser", a.handleSandboxLaunchBrowser)
	mux.HandleFunc("/api/sandbox/close-all", a.handleSandboxCloseAll)
	mux.HandleFunc("/api/sandbox/interact", a.handleSandboxInteract)
	mux.HandleFunc("/live", a.handleLivePage)
	mux.HandleFunc("/api/live/state", a.handleLiveState)
	mux.HandleFunc("/api/live/tasks", a.handleLiveTasks)
	mux.HandleFunc("/api/live/tab/new", a.handleLiveNewTab)
	mux.HandleFunc("/api/live/task/stop", a.handleLiveStopTask)
	mux.HandleFunc("/api/live/ws", a.handleLiveWS)
	mux.HandleFunc("/api/live/frame", a.handleLiveFrame)
	mux.HandleFunc("/api/live/stream", a.handleLiveStream)
	mux.HandleFunc("/api/live/input", a.handleLiveInput)
	mux.HandleFunc("/api/live/stop", a.handleLiveStop)
	mux.HandleFunc("/api/projects", a.handleProjectsList)
	mux.HandleFunc("/api/projects/create", a.handleProjectCreate)
	mux.HandleFunc("/api/projects/update", a.handleProjectUpdate)
	mux.HandleFunc("/api/projects/delete", a.handleProjectDelete)
	mux.HandleFunc("/api/projects/active", a.handleProjectActivate)
	mux.HandleFunc("/api/projects/chat/assign", a.handleProjectChatAssign)
	mux.HandleFunc("/api/projects/chat/remove", a.handleProjectChatRemove)
	mux.HandleFunc("/api/projects/discover", a.handleProjectDiscover)
	mux.HandleFunc("/api/projects/open-folder", a.handleProjectOpenFolder)
	mux.HandleFunc("/api/projects/pick-folder", a.handleProjectPickFolder)
	mux.HandleFunc("/api/ui/state", a.handleWorkflowUIState)
	mux.HandleFunc("/api/ui/progress/clear", a.handleWorkflowProgressClear)
	mux.HandleFunc("/api/ui/choice/answer", a.handleWorkflowChoiceAnswer)
	mux.HandleFunc("/api/open-extension-dir", a.handleOpenExtensionDir)
	mux.HandleFunc("/api/open-console-window", a.handleOpenConsoleWindow)
	mux.HandleFunc("/api/config/export", a.handleConfigExport)
	mux.HandleFunc("/api/config/import", a.handleConfigImport)
	mux.HandleFunc("/api/config/restore-backup", a.handleConfigRestoreBackup)
	if a.media != nil {
		mux.Handle("/v/", a.media)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.Split(r.Host, ":")[0]
		if host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "Admin UI is loopback-only", http.StatusForbidden)
			return
		}
		if !isAllowedAdminOrigin(r) {
			http.Error(w, "cross-origin request rejected", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *Server) handleOpenConsoleWindow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	adminURL := "http://" + r.Host
	reused, err := tray.OpenAppWindow(adminURL, 1180, 780)
	if err != nil {
		http.Error(w, "failed to open console window: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": adminURL, "reused": reused})
}

// isAllowedAdminOrigin blocks cross-site browser requests while allowing
// same-origin requests, the bundled extension (chrome-extension://), and
// non-browser clients such as curl that send neither Origin nor Sec-Fetch-Site.
func isAllowedAdminOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if origin == "null" {
			return false
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		if u.Scheme == "chrome-extension" {
			return true
		}
		return u.Scheme == "http" && strings.EqualFold(u.Host, r.Host)
	}
	// Top-level navigations and iframe embeds (e.g. the extension opening /live)
	// carry no Origin header. Safe methods cannot mutate state and their responses
	// are not readable cross-origin without CORS, so allow them here.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		ru, err := url.Parse(ref)
		if err != nil || ru.Scheme != "http" || !strings.EqualFold(ru.Host, r.Host) {
			return false
		}
	}
	return true
}

func (a *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	cfg := a.cfgMgr.Get()
	textPath, jsonlPath := a.log.LogFiles()
	mediaCount := 0
	if a.media != nil {
		mediaCount = len(a.media.List(100))
	}
	var sbStatus map[string]any
	if a.sandbox != nil {
		sbStatus = a.sandbox.Status()
	}
	writeJSON(w, map[string]any{
		"ok":                   true,
		"version":              mcp.ServerVersion,
		"pid":                  os.Getpid(),
		"uptimeSec":            int64(time.Since(a.startTime).Seconds()),
		"memAllocMB":           float64(mem.Alloc) / (1024 * 1024),
		"memSysMB":             float64(mem.Sys) / (1024 * 1024),
		"goroutines":           runtime.NumGoroutine(),
		"toolCount":            a.mcpSrv.ToolCount(),
		"mediaCount":           mediaCount,
		"sandbox":              sbStatus,
		"endpoint":             cfg.MaskedEndpointURL(),
		"relayConfigured":      cfg.RelayBaseURL != "" && cfg.RelayAdminToken != "",
		"relayBaseUrl":         cfg.RelayBaseURL,
		"visionConfigured":     strings.TrimSpace(cfg.VisionAPIKey) != "",
		"visionModel":          cfg.VisionModel,
		"autostart":            a.autostartOn.Load(),
		"readOnlyMode":         cfg.ReadOnlyMode,
		"disableShell":         cfg.DisableShell,
		"disableNotifications": cfg.DisableNotifications,
		"allowForegroundInput": cfg.AllowForegroundInput,
		"workspaceLock":        cfg.WorkspaceLock,
		"executionMode":        cfg.ExecutionMode,
		"autoApproveWeb":       cfg.AutoApproveWeb,
		"browserBlockPrivate":  cfg.BrowserBlockPrivate,
		"browserAllowedHosts":  cfg.BrowserAllowedHosts,
		"uiTheme":              cfg.UITheme,
		"defaultWorkspaceDir":  cfg.DefaultWorkspaceDir,
		"preventSleep":         cfg.PreventSleep,
		"allowedRoots":         cfg.AllowedRoots,
		"tunnel":               a.tun.Status(),
		"metrics":              a.mcpSrv.MetricsSnapshot(),
		"textLogFile":          textPath,
		"jsonlLogFile":         jsonlPath,
	})
}

func (a *Server) handleTools(w http.ResponseWriter, _ *http.Request) {
	toolsList := a.mcpSrv.ListTools()
	metrics := a.mcpSrv.MetricsSnapshot()
	mMap := make(map[string]mcp.ToolMetric, len(metrics))
	for _, m := range metrics {
		mMap[m.Name] = m
	}
	disabled := map[string]bool{}
	for _, d := range a.cfgMgr.Get().DisabledTools {
		disabled[d] = true
	}
	customMap := map[string]CustomToolSpec{}
	if a.customTools != nil {
		customMap = a.customTools.getMap()
	}

	type toolRow struct {
		Name        string          `json:"name"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		ReadOnly    bool            `json:"readOnly"`
		Enabled     bool            `json:"enabled"`
		IsCustom    bool            `json:"isCustom"`
		CustomSpec  *CustomToolSpec `json:"customSpec,omitempty"`
		InputSchema any             `json:"inputSchema,omitempty"`
		Calls       int64           `json:"calls"`
		Errors      int64           `json:"errors"`
		AvgMs       float64         `json:"avgMs"`
		MaxMs       int64           `json:"maxMs"`
	}
	rows := make([]toolRow, 0, len(toolsList))
	enabledCount := 0
	customCount := 0
	for _, t := range toolsList {
		m := mMap[t.Name]
		en := !disabled[t.Name]
		if en {
			enabledCount++
		}
		var cspec *CustomToolSpec
		if t.IsCustom {
			customCount++
			if sp, ok := customMap[t.Name]; ok {
				spCopy := sp
				cspec = &spCopy
			}
		}
		rows = append(rows, toolRow{
			Name:        t.Name,
			Title:       t.Annotations.Title,
			Description: t.Description,
			ReadOnly:    t.Annotations.ReadOnlyHint,
			Enabled:     en,
			IsCustom:    t.IsCustom,
			CustomSpec:  cspec,
			InputSchema: t.InputSchema,
			Calls:       m.Calls,
			Errors:      m.Errors,
			AvgMs:       m.AvgMs,
			MaxMs:       m.MaxMs,
		})
	}
	writeJSON(w, map[string]any{
		"tools":        rows,
		"enabledCount": enabledCount,
		"customCount":  customCount,
	})
}

// handleToolPreset applies a one-click tool visibility preset by rewriting
// DisabledTools. Presets: writing (read/write/search/memory only), coding
// (desktop/browser/media tools off), full (everything on). Custom tools are
// always kept enabled.
func (a *Server) handleToolPreset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Preset string `json:"preset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	preset := strings.ToLower(strings.TrimSpace(body.Preset))
	all := a.mcpSrv.ListTools()
	var disabled []string
	switch preset {
	case "full":
		disabled = nil
	case "writing":
		allowed := map[string]bool{
			"read_file": true, "write_file": true, "edit_file": true,
			"find_files": true, "grep_search": true, "local_memory": true,
			"undo_last_edit": true,
		}
		for _, t := range all {
			if t.IsCustom || allowed[t.Name] {
				continue
			}
			disabled = append(disabled, t.Name)
		}
	case "coding":
		for _, t := range all {
			switch t.Name {
			case "desktop_input", "desktop_clipboard", "window_control", "sandbox_desktop", "browser_control", "preview_media":
				disabled = append(disabled, t.Name)
			}
		}
	default:
		http.Error(w, "preset must be one of: writing, coding, full", http.StatusBadRequest)
		return
	}
	if err := a.cfgMgr.Update(func(c *config.Config) {
		c.DisabledTools = disabled
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	enabledCount := len(all) - len(disabled)
	a.log.Info("admin", "Applied tool preset from Admin UI", map[string]any{
		"preset":        preset,
		"disabledCount": len(disabled),
		"enabledCount":  enabledCount,
	})
	writeJSON(w, map[string]any{
		"ok":            true,
		"preset":        preset,
		"disabledTools": disabled,
		"enabledCount":  enabledCount,
		"toolCount":     len(all),
	})
}

func (a *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	level := r.URL.Query().Get("level")
	contains := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 200
	}
	writeJSON(w, map[string]any{
		"logs": a.log.Recent(level, contains, limit),
	})
}

func (a *Server) handleDownloadLogs(w http.ResponseWriter, _ *http.Request) {
	textPath, _ := a.log.LogFiles()
	data, err := os.ReadFile(textPath)
	if err != nil {
		http.Error(w, "log file not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="mcp-hub.log"`)
	_, _ = w.Write(data)
}

func (a *Server) handleCheckpoints(w http.ResponseWriter, _ *http.Request) {
	cps, err := a.guard.ListCheckpoints(40)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"checkpoints": cps})
}

func (a *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cp, err := a.guard.RestoreCheckpoint(body.ID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.log.Info("admin", "Restored checkpoint from Admin UI", map[string]any{"id": cp.ID, "path": cp.Path})
	writeJSON(w, map[string]any{"ok": true, "restored": cp})
}

func (a *Server) handlePolicy(w http.ResponseWriter, r *http.Request) {
	setExtCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ReadOnlyMode         *bool   `json:"readOnlyMode"`
		DisableShell         *bool   `json:"disableShell"`
		DisableNotifications *bool   `json:"disableNotifications"`
		AllowForegroundInput *bool   `json:"allowForegroundInput"`
		WorkspaceLock        *bool   `json:"workspaceLock"`
		ExecutionMode        *string `json:"executionMode"`
		AutoApproveWeb       *bool   `json:"autoApproveWeb"`
		BrowserBlockPrivate  *bool   `json:"browserBlockPrivate"`
		UITheme              *string `json:"uiTheme"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	err := a.cfgMgr.Update(func(c *config.Config) {
		if body.ReadOnlyMode != nil {
			c.ReadOnlyMode = *body.ReadOnlyMode
		}
		if body.DisableShell != nil {
			c.DisableShell = *body.DisableShell
		}
		if body.DisableNotifications != nil {
			c.DisableNotifications = *body.DisableNotifications
		}
		if body.AllowForegroundInput != nil {
			c.AllowForegroundInput = *body.AllowForegroundInput
		}
		if body.WorkspaceLock != nil {
			c.WorkspaceLock = *body.WorkspaceLock
		}
		if body.ExecutionMode != nil {
			switch strings.ToLower(strings.TrimSpace(*body.ExecutionMode)) {
			case "turbo", "balanced", "confirm":
				c.ExecutionMode = strings.ToLower(strings.TrimSpace(*body.ExecutionMode))
			}
		}
		if body.AutoApproveWeb != nil {
			c.AutoApproveWeb = *body.AutoApproveWeb
		}
		if body.BrowserBlockPrivate != nil {
			c.BrowserBlockPrivate = *body.BrowserBlockPrivate
		}
		if body.UITheme != nil {
			switch strings.ToLower(strings.TrimSpace(*body.UITheme)) {
			case "ukiyo", "mincho", "stained", "manga", "windchime", "ramune", "station":
				c.UITheme = strings.ToLower(strings.TrimSpace(*body.UITheme))
			}
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cur := a.cfgMgr.Get()
	a.log.Warn("admin", "Updated security policy via Admin UI", map[string]any{
		"readOnlyMode":         cur.ReadOnlyMode,
		"disableShell":         cur.DisableShell,
		"disableNotifications": cur.DisableNotifications,
		"allowForegroundInput": cur.AllowForegroundInput,
		"workspaceLock":        cur.WorkspaceLock,
		"executionMode":        cur.ExecutionMode,
		"autoApproveWeb":       cur.AutoApproveWeb,
		"browserBlockPrivate":  cur.BrowserBlockPrivate,
	})
	writeJSON(w, map[string]any{
		"ok":                  true,
		"workspaceLock":       cur.WorkspaceLock,
		"executionMode":       cur.ExecutionMode,
		"autoApproveWeb":      cur.AutoApproveWeb,
		"uiTheme":             cur.UITheme,
		"defaultWorkspaceDir": cur.DefaultWorkspaceDir,
	})
}

func (a *Server) handleWorkflowUIState(w http.ResponseWriter, r *http.Request) {
	setExtCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	cfg := a.cfgMgr.Get()
	out := map[string]any{
		"ok":                  true,
		"executionMode":       cfg.ExecutionMode,
		"autoApproveWeb":      cfg.AutoApproveWeb,
		"uiTheme":             cfg.UITheme,
		"workspaceLock":       cfg.WorkspaceLock,
		"defaultWorkspaceDir": cfg.DefaultWorkspaceDir,
		"progress":            nil,
		"pendingChoices":      []any{},
	}
	if a.workflowUI != nil {
		snap := a.workflowUI.WorkflowSnapshot()
		if v, ok := snap["progress"]; ok {
			out["progress"] = v
		}
		if v, ok := snap["pendingChoices"]; ok {
			out["pendingChoices"] = v
		}
	}
	writeJSON(w, out)
}

func (a *Server) handleWorkflowProgressClear(w http.ResponseWriter, r *http.Request) {
	setExtCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.workflowUI != nil {
		a.workflowUI.ClearWorkflowProgress()
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *Server) handleWorkflowChoiceAnswer(w http.ResponseWriter, r *http.Request) {
	setExtCORS(w)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ID        string          `json:"id"`
		Answers   json.RawMessage `json:"answers"`
		Note      string          `json:"note"`
		Cancelled bool            `json:"cancelled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if a.workflowUI == nil {
		http.Error(w, "workflow UI provider unavailable", http.StatusServiceUnavailable)
		return
	}
	ok, msg := a.workflowUI.AnswerWorkflowChoiceJSON(strings.TrimSpace(body.ID), body.Answers, body.Note, body.Cancelled)
	writeJSON(w, map[string]any{"ok": ok, "status": msg})
}

func (a *Server) handleRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Action string `json:"action"` // add | remove
		Path   string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	clean := filepath.Clean(strings.TrimSpace(body.Path))
	if clean == "" || clean == "." {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	if body.Action == "add" {
		if !filepath.IsAbs(clean) {
			http.Error(w, "must be an absolute directory path", http.StatusBadRequest)
			return
		}
		if st, err := os.Stat(clean); err != nil || !st.IsDir() {
			http.Error(w, "directory does not exist: "+clean, http.StatusBadRequest)
			return
		}
	}

	err := a.cfgMgr.Update(func(c *config.Config) {
		switch body.Action {
		case "add":
			for _, ex := range c.AllowedRoots {
				if strings.EqualFold(filepath.Clean(ex), clean) {
					return
				}
			}
			c.AllowedRoots = append(c.AllowedRoots, clean)
		case "remove":
			var next []string
			for _, ex := range c.AllowedRoots {
				if !strings.EqualFold(filepath.Clean(ex), clean) {
					next = append(next, ex)
				}
			}
			c.AllowedRoots = next
		}
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.log.Info("admin", "Updated allowedRoots via Admin UI", map[string]any{"action": body.Action, "path": clean})
	writeJSON(w, map[string]any{"ok": true, "allowedRoots": a.cfgMgr.Get().AllowedRoots})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func (a *Server) handleUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(adminHTML)
}

func (a *Server) handleAvatar(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	_, _ = w.Write(geminiChanPNG)
}

func (a *Server) handleRotateSecret(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	newPath := "/mcp-" + hex.EncodeToString(b)

	if err := a.cfgMgr.Update(func(c *config.Config) {
		c.SecretPath = newPath
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	fullURL := a.cfgMgr.Get().PermanentEndpointURL()
	if fullURL != "" {
		_ = os.WriteFile(filepath.Join(a.cfgMgr.DataDir(), "permanent-public-url.txt"), []byte(fullURL), 0o600)
	}
	a.log.Warn("admin", "Rotated MCP secretPath via Admin UI (old URL invalidated)", map[string]any{
		"masked": a.cfgMgr.Get().MaskedEndpointURL(),
	})
	writeJSON(w, map[string]any{
		"ok":       true,
		"endpoint": fullURL,
		"masked":   a.cfgMgr.Get().MaskedEndpointURL(),
	})
}

func (a *Server) handleEndpoint(w http.ResponseWriter, _ *http.Request) {
	cfg := a.cfgMgr.Get()
	writeJSON(w, map[string]any{
		"ok":       true,
		"endpoint": cfg.PermanentEndpointURL(),
		"masked":   cfg.MaskedEndpointURL(),
	})
}

func (a *Server) handleRelay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RelayBaseURL    string `json:"relayBaseUrl"`
		RelayAdminToken string `json:"relayAdminToken"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rawURL := strings.TrimSpace(body.RelayBaseURL)
	token := strings.TrimSpace(body.RelayAdminToken)
	if rawURL == "" {
		http.Error(w, "请输入 Cloudflare Workers 隧道地址", http.StatusBadRequest)
		return
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil {
		http.Error(w, "隧道地址必须是 https:// 地址，例如 https://gemini-mcp-relay.xxx.workers.dev", http.StatusBadRequest)
		return
	}
	baseURL := u.Scheme + "://" + u.Host

	cur := a.cfgMgr.Get()
	if token == "" {
		token = cur.RelayAdminToken
	}
	if token == "" {
		http.Error(w, "请输入隧道口令（部署 Worker 时填写的 RELAY_ADMIN_TOKEN）", http.StatusBadRequest)
		return
	}

	if err := a.cfgMgr.Update(func(c *config.Config) {
		c.RelayBaseURL = baseURL
		c.RelayAdminToken = token
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	fullURL := a.cfgMgr.Get().PermanentEndpointURL()
	if fullURL != "" {
		_ = os.WriteFile(filepath.Join(a.cfgMgr.DataDir(), "permanent-public-url.txt"), []byte(fullURL), 0o600)
	}
	a.log.Info("admin", "Updated Cloudflare relay config via Setup Wizard", map[string]any{"relayBaseUrl": baseURL})
	a.tun.Reconnect()

	// Wait briefly (up to 3.5s) so the UI immediately sees the live connection result
	deadline := time.Now().Add(3500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if a.tun.Status().Connected {
			break
		}
		time.Sleep(180 * time.Millisecond)
	}
	st := a.tun.Status()
	writeJSON(w, map[string]any{
		"ok":        true,
		"connected": st.Connected,
		"lastError": st.LastError,
		"endpoint":  fullURL,
		"masked":    a.cfgMgr.Get().MaskedEndpointURL(),
	})
}

func (a *Server) handleVisionConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		VisionAPIKey string `json:"visionApiKey"`
		VisionModel  string `json:"visionModel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := a.cfgMgr.Update(func(c *config.Config) {
		c.VisionAPIKey = strings.TrimSpace(body.VisionAPIKey)
		if strings.TrimSpace(body.VisionModel) != "" {
			c.VisionModel = strings.TrimSpace(body.VisionModel)
		}
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.log.Info("admin", "Updated optional AI Vision API config via Admin UI", map[string]any{
		"configured": strings.TrimSpace(a.cfgMgr.Get().VisionAPIKey) != "",
		"model":      a.cfgMgr.Get().VisionModel,
	})
	writeJSON(w, map[string]any{"ok": true, "configured": strings.TrimSpace(a.cfgMgr.Get().VisionAPIKey) != ""})
}

func (a *Server) handleAutostart(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		on := IsAutostartEnabled()
		a.autostartOn.Store(on)
		writeJSON(w, map[string]any{"ok": true, "enabled": on})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := SetAutostart(body.Enabled); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	a.autostartOn.Store(body.Enabled)
	a.log.Info("admin", "Updated Windows autostart task via Admin UI", map[string]any{"enabled": body.Enabled})
	writeJSON(w, map[string]any{"ok": true, "enabled": body.Enabled})
}

func (a *Server) matchMediaProject(mediaPath string, projs []ProjectItem) (id, name, color string) {
	cleanMedia := strings.ToLower(filepath.Clean(mediaPath))
	bestLen := -1
	for _, p := range projs {
		if strings.TrimSpace(p.Path) == "" {
			continue
		}
		cleanProj := strings.ToLower(filepath.Clean(p.Path))
		if cleanMedia == cleanProj || strings.HasPrefix(cleanMedia, cleanProj+string(os.PathSeparator)) {
			if len(cleanProj) > bestLen {
				bestLen = len(cleanProj)
				id = p.ID
				name = p.Name
				color = p.Color
			}
		}
	}
	if id == "" {
		return "_other", "其他目录", "#94A3B8"
	}
	if color == "" {
		color = "#22A090"
	}
	return id, name, color
}

func (a *Server) snapshotProjects() []ProjectItem {
	if a.projects == nil {
		return nil
	}
	a.projects.mu.RLock()
	defer a.projects.mu.RUnlock()
	out := make([]ProjectItem, len(a.projects.data.Projects))
	copy(out, a.projects.data.Projects)
	return out
}

func (a *Server) handleMediaList(w http.ResponseWriter, _ *http.Request) {
	if a.media == nil {
		writeJSON(w, map[string]any{"items": []any{}, "missingCount": 0})
		return
	}
	items := a.media.List(120)
	projs := a.snapshotProjects()
	type row struct {
		*media.Item
		URLs         media.URLs `json:"urls"`
		Exists       bool       `json:"exists"`
		ProjectID    string     `json:"projectId"`
		ProjectName  string     `json:"projectName"`
		ProjectColor string     `json:"projectColor"`
	}
	out := make([]row, 0, len(items))
	missingCount := 0
	for _, it := range items {
		_, statErr := os.Stat(it.Path)
		exists := statErr == nil
		if !exists {
			missingCount++
		}
		pid, pname, pcol := a.matchMediaProject(it.Path, projs)
		out = append(out, row{
			Item:         it,
			URLs:         a.media.BuildURLs(it),
			Exists:       exists,
			ProjectID:    pid,
			ProjectName:  pname,
			ProjectColor: pcol,
		})
	}
	writeJSON(w, map[string]any{"items": out, "missingCount": missingCount})
}

func (a *Server) handleMediaOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.media == nil {
		http.Error(w, "media store unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Token  string `json:"token"`
		ID     string `json:"id"`
		Reveal bool   `json:"reveal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tok := strings.TrimSpace(body.Token)
	if tok == "" {
		tok = strings.TrimSpace(body.ID)
	}
	it, ok := a.media.Get(tok)
	if !ok {
		http.Error(w, "media item not found or expired", http.StatusNotFound)
		return
	}
	resolved, err := a.guard.ResolvePath(it.Path, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if _, err := os.Stat(resolved); err != nil {
		http.Error(w, "原文件已不存在或已被移动", http.StatusNotFound)
		return
	}
	if err := media.OpenLocalFile(resolved, body.Reveal); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

func (a *Server) handleMediaDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.media == nil {
		http.Error(w, "media store unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Token      string `json:"token"`
		ID         string `json:"id"`
		DeleteFile bool   `json:"deleteFile"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	tok := strings.TrimSpace(body.Token)
	if tok == "" {
		tok = strings.TrimSpace(body.ID)
	}
	if body.DeleteFile {
		if it, ok := a.media.Get(tok); ok {
			// Manual admin Recycle Bin delete checks allowedRoots & sensitive paths,
			// without tripping the AI-only Active Project Workspace Lock.
			resolved, err := a.guard.ResolvePath(it.Path, false)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			if err := media.TrashLocalFile(resolved); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	a.media.Delete(tok)
	writeJSON(w, map[string]any{"ok": true})
}

func (a *Server) handleMediaDeleteBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.media == nil {
		http.Error(w, "media store unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Tokens      []string `json:"tokens"`
		DeleteFiles bool     `json:"deleteFiles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	removed := 0
	trashed := 0
	errs := []string{}
	for _, rawTok := range body.Tokens {
		tok := strings.TrimSpace(rawTok)
		if tok == "" {
			continue
		}
		if body.DeleteFiles {
			if it, ok := a.media.Get(tok); ok {
				// Manual admin Recycle Bin delete checks allowedRoots & sensitive paths,
				// without tripping the AI-only Active Project Workspace Lock.
				resolved, err := a.guard.ResolvePath(it.Path, false)
				if err != nil {
					errs = append(errs, it.FileName+": "+err.Error())
					continue
				}
				if err := media.TrashLocalFile(resolved); err != nil {
					errs = append(errs, it.FileName+": "+err.Error())
					continue
				}
				trashed++
			}
		}
		a.media.Delete(tok)
		removed++
	}
	writeJSON(w, map[string]any{
		"ok":      true,
		"removed": removed,
		"trashed": trashed,
		"errors":  errs,
	})
}

func (a *Server) handleMediaPruneMissing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.media == nil {
		writeJSON(w, map[string]any{"ok": true, "pruned": 0})
		return
	}
	items := a.media.List(200)
	pruned := 0
	for _, it := range items {
		if _, err := os.Stat(it.Path); err != nil && os.IsNotExist(err) {
			a.media.Delete(it.Token)
			pruned++
		}
	}
	writeJSON(w, map[string]any{"ok": true, "pruned": pruned})
}

func (a *Server) handleSandboxStatus(w http.ResponseWriter, _ *http.Request) {
	if a.sandbox == nil {
		writeJSON(w, map[string]any{"supported": false, "active": false})
		return
	}
	writeJSON(w, a.sandbox.Status())
}

func (a *Server) handleSandboxFrame(w http.ResponseWriter, r *http.Request) {
	if a.sandbox == nil {
		http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
		return
	}
	hwndInt, _ := strconv.ParseUint(r.URL.Query().Get("hwnd"), 10, 64)
	pngBytes, cw, ch, err := a.sandbox.CaptureCanvas(uintptr(hwndInt), false, 1440)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Canvas-Width", strconv.Itoa(cw))
	w.Header().Set("X-Canvas-Height", strconv.Itoa(ch))
	_, _ = w.Write(pngBytes)
}

func (a *Server) handleSandboxLaunchBrowser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.sandbox == nil {
		http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	candidates := []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
	}
	var bin string
	for _, c := range candidates {
		if c != "" {
			if _, err := os.Stat(c); err == nil {
				bin = c
				break
			}
		}
	}
	if bin == "" {
		http.Error(w, "Chrome/Edge not found", http.StatusNotFound)
		return
	}
	profileDir := filepath.Join(a.cfgMgr.DataDir(), "browser-profile")
	pid, err := a.sandbox.LaunchChrome(bin, profileDir, a.cfgMgr.Get().ChromeDebugPort(), body.URL)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "pid": pid, "desktop": `WinSta0\GeminiSandbox`})
}

func (a *Server) handleSandboxCloseAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.sandbox == nil {
		writeJSON(w, map[string]any{"ok": true, "killed": 0})
		return
	}
	killed := a.sandbox.CloseAll()
	writeJSON(w, map[string]any{"ok": true, "killed": killed})
}

func (a *Server) handleSandboxInteract(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if a.sandbox == nil {
		http.Error(w, "sandbox unavailable", http.StatusServiceUnavailable)
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	act, _ := body["action"].(string)
	var hwnd uintptr
	if hv, ok := body["hwnd"].(float64); ok {
		hwnd = uintptr(hv)
	}
	res, err := a.sandbox.Interact(hwnd, act, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, res)
}
