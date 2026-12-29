package mcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/security"
)

const (
	ServerName    = "Gemini MCP Hub"
	ServerVersion = "2.6.0"
	ProtocolVer   = "2025-03-26"
)

type ContentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type ToolResult struct {
	Content []ContentItem `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func TextResult(text string) *ToolResult {
	return &ToolResult{Content: []ContentItem{{Type: "text", Text: text}}}
}

func JSONResult(v any) *ToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ErrorResult(err.Error())
	}
	return TextResult(string(b))
}

func ErrorResult(msg string) *ToolResult {
	return &ToolResult{
		Content: []ContentItem{{Type: "text", Text: msg}},
		IsError: true,
	}
}

type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations ToolAnnotations `json:"annotations"`
	IsCustom    bool            `json:"-"`
	Handler     func(ctx context.Context, args map[string]any) (*ToolResult, error) `json:"-"`
}

type ToolMetric struct {
	Name     string  `json:"name"`
	Calls    int64   `json:"calls"`
	Errors   int64   `json:"errors"`
	AvgMs    float64 `json:"avgMs"`
	MaxMs    int64   `json:"maxMs"`
	LastCall string  `json:"lastCall,omitempty"`
}

type rawMetric struct {
	calls    int64
	errors   int64
	totalMs  int64
	maxMs    int64
	lastCall time.Time
}

type Server struct {
	cfgMgr    *config.Manager
	log       *logger.Logger
	guard     *security.Guard
	startTime time.Time

	mu        sync.RWMutex
	tools     map[string]*ToolDef
	toolOrder []string
	sessions  map[string]time.Time
	metrics   map[string]*rawMetric

	reqSeq       atomic.Int64
	healthExtras func() map[string]any
	mediaHandler http.Handler
	stopCh       chan struct{}
	closeOnce    sync.Once
}

func NewServer(cfgMgr *config.Manager, log *logger.Logger, guard *security.Guard) *Server {
	s := &Server{
		cfgMgr:    cfgMgr,
		log:       log,
		guard:     guard,
		startTime: time.Now(),
		tools:     make(map[string]*ToolDef),
		sessions:  make(map[string]time.Time),
		metrics:   make(map[string]*rawMetric),
		stopCh:    make(chan struct{}),
	}
	go func() {
		t := time.NewTicker(30 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-s.stopCh:
				return
			case <-t.C:
				cutoff := time.Now().Add(-24 * time.Hour)
				s.mu.Lock()
				for id, ts := range s.sessions {
					if ts.Before(cutoff) {
						delete(s.sessions, id)
					}
				}
				s.mu.Unlock()
			}
		}
	}()
	return s
}

// Close stops background housekeeping goroutines cleanly.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		close(s.stopCh)
	})
}

func (s *Server) SetHealthExtras(fn func() map[string]any) {
	s.healthExtras = fn
}

func (s *Server) SetMediaHandler(h http.Handler) {
	s.mediaHandler = h
}

func (s *Server) Register(t *ToolDef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[t.Name]; !exists {
		s.toolOrder = append(s.toolOrder, t.Name)
	}
	s.tools[t.Name] = t
}

func (s *Server) Unregister(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.tools[name]; !exists {
		return false
	}
	delete(s.tools, name)
	for i, n := range s.toolOrder {
		if n == name {
			s.toolOrder = append(s.toolOrder[:i], s.toolOrder[i+1:]...)
			break
		}
	}
	return true
}

func (s *Server) customToolSet() map[string]bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]bool)
	for name, td := range s.tools {
		if td != nil && td.IsCustom {
			out[name] = true
		}
	}
	return out
}

func (s *Server) allToolNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.toolOrder...)
}

func (s *Server) IsToolDisabled(name string) bool {
	if s.cfgMgr == nil {
		return false
	}
	cfg := s.cfgMgr.Get()
	disabled := cfg.EffectiveDisabledTools(cfg.DefaultWorkspaceDir, s.allToolNames(), s.customToolSet())
	return disabled[name]
}

func (s *Server) ToolCount() int {
	var disabled map[string]bool
	if s.cfgMgr != nil {
		cfg := s.cfgMgr.Get()
		disabled = cfg.EffectiveDisabledTools(cfg.DefaultWorkspaceDir, s.allToolNames(), s.customToolSet())
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for name := range s.tools {
		if !disabled[name] {
			n++
		}
	}
	return n
}

func (s *Server) ListTools() []*ToolDef {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*ToolDef, 0, len(s.toolOrder))
	for _, name := range s.toolOrder {
		out = append(out, s.tools[name])
	}
	return out
}

func (s *Server) CallToolInternal(ctx context.Context, name string, args map[string]any) *ToolResult {
	reqID := fmt.Sprintf("pipe-%d", s.reqSeq.Add(1))
	if args == nil {
		args = map[string]any{}
	}
	return s.executeTool(ctx, reqID, name, args)
}

func (s *Server) MetricsSnapshot() []ToolMetric {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ToolMetric, 0, len(s.metrics))
	for name, m := range s.metrics {
		avg := 0.0
		if m.calls > 0 {
			avg = float64(m.totalMs) / float64(m.calls)
		}
		tm := ToolMetric{
			Name:   name,
			Calls:  m.calls,
			Errors: m.errors,
			AvgMs:  avg,
			MaxMs:  m.maxMs,
		}
		if !m.lastCall.IsZero() {
			tm.LastCall = m.lastCall.Format("15:04:05")
		}
		out = append(out, tm)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Calls > out[j].Calls })
	return out
}

func (s *Server) recordMetric(name string, durMs int64, isErr bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.metrics[name]
	if !ok {
		m = &rawMetric{}
		s.metrics[name] = m
	}
	m.calls++
	if isErr {
		m.errors++
	}
	m.totalMs += durMs
	if durMs > m.maxMs {
		m.maxMs = durMs
	}
	m.lastCall = time.Now()
}

func newID(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			s.handleHealth(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v/") && s.mediaHandler != nil {
			s.mediaHandler.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/.well-known/") {
			http.NotFound(w, r)
			return
		}

		cfg := s.cfgMgr.Get()
		if subtle.ConstantTimeCompare([]byte(r.URL.Path), []byte(cfg.SecretPath)) != 1 {
			s.log.Warn("http", "Rejected request to unknown path", map[string]any{
				"method": r.Method,
				"path":   r.URL.Path,
			})
			http.NotFound(w, r)
			return
		}

		s.handleMCP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	payload := map[string]any{
		"ok":        true,
		"service":   "gemini-mcp-hub",
		"name":      ServerName,
		"version":   ServerVersion,
		"runtime":   "go-native",
		"uptimeSec": int64(time.Since(s.startTime).Seconds()),
		"toolCount": s.ToolCount(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, Mcp-Session-Id, MCP-Protocol-Version, Authorization")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")

	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method == http.MethodDelete {
		sid := r.Header.Get("Mcp-Session-Id")
		if sid != "" {
			s.mu.Lock()
			delete(s.sessions, sid)
			s.mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method == http.MethodGet {
		// Per MCP Streamable HTTP 2025-03-26 spec: stateless JSON-POST servers MUST return 405
		// so clients (like Gemini Connectors) don't hang waiting on an idle GET SSE stream.
		s.log.Info("mcp", "GET /mcp returned 405 (stateless Streamable HTTP POST mode)")
		w.Header().Set("Allow", "POST, DELETE, OPTIONS")
		http.Error(w, "Method Not Allowed: use POST for MCP JSON-RPC requests", http.StatusMethodNotAllowed)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	// Support single request or JSON-RPC batch
	if strings.HasPrefix(trimmed, "[") {
		var batch []rpcRequest
		if err := json.Unmarshal(body, &batch); err != nil {
			writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "Parse error"}})
			return
		}
		var responses []rpcResponse
		var createdSID string
		for _, req := range batch {
			resp, sid := s.dispatchRPC(r.Context(), req)
			if sid != "" {
				createdSID = sid
			}
			if resp != nil {
				responses = append(responses, *resp)
			}
		}
		if createdSID != "" {
			w.Header().Set("Mcp-Session-Id", createdSID)
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(responses)
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "Parse error"}})
		return
	}

	resp, createdSID := s.dispatchRPC(r.Context(), req)
	if createdSID != "" {
		w.Header().Set("Mcp-Session-Id", createdSID)
	}
	if resp == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPC(w, *resp)
}

func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) dispatchRPC(ctx context.Context, req rpcRequest) (*rpcResponse, string) {
	isNotification := len(req.ID) == 0 || string(req.ID) == "null"
	reqID := fmt.Sprintf("r%d", s.reqSeq.Add(1))
	start := time.Now()

	switch req.Method {
	case "initialize":
		sid := newID(16)
		s.mu.Lock()
		s.sessions[sid] = time.Now()
		s.mu.Unlock()
		s.log.Log(logger.LevelInfo, "mcp", "Client initialized session", reqID, time.Since(start).Milliseconds(), map[string]any{
			"session": sid[:8],
		})
		cfg := s.cfgMgr.Get()
		var instrParts []string
		if strings.TrimSpace(cfg.DefaultWorkspaceDir) != "" {
			lockNote := ""
			if cfg.WorkspaceLock {
				lockNote = " Write operations outside this directory are BLOCKED by Active Project Workspace Lock."
			}
			instrParts = append(instrParts, fmt.Sprintf(
				"ACTIVE PROJECT WORKSPACE: %s.%s Unless the user explicitly requests a different path, ALL new projects, files, scripts, builds, screenshots, and commands MUST be created and executed inside %s (or use relative paths which automatically resolve inside it). Do NOT use older directories mentioned in past local_memory notes.",
				cfg.DefaultWorkspaceDir, lockNote, cfg.DefaultWorkspaceDir,
			))
		}
		switch strings.ToLower(cfg.EffectiveExecutionMode(cfg.DefaultWorkspaceDir)) {
		case "turbo":
			instrParts = append(instrParts, "EXECUTION MODE: TURBO (Full Autonomy). Execute multi-step builds, installs, tests, scripts, edits, and browser verifications end-to-end autonomously using run_pipeline and edit_and_verify WITHOUT stopping to ask routine permission. Only call ask_user_choice when genuinely ambiguous or destructive.")
		case "confirm":
			instrParts = append(instrParts, "EXECUTION MODE: CONFIRM. Before executing destructive commands, deleting files, or starting large multi-file refactors, call ask_user_choice to get explicit user confirmation.")
		default:
			instrParts = append(instrParts, "EXECUTION MODE: BALANCED. Auto-run safe local builds, tests, reads, and workspace edits; call ask_user_choice when major design forks or risky operations need user input.")
		}
		instrParts = append(instrParts, "ANTIGRAVITY-STYLE LIVE UI: For any multi-step task (3+ steps), call update_progress with your ordered step checklist (marking the current step 'in_progress' and finished steps 'done') so the user sees a live collapsible progress card inside Gemini Web. Whenever you want the user to pick between options or confirm a decision, call ask_user_choice to show an interactive clickable choice card inside Gemini Web instead of listing plain-text A/B/C choices.")
		wsInstr := strings.Join(instrParts, "\n")
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ProtocolVer,
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    ServerName,
					"version": ServerVersion,
				},
				"instructions": wsInstr,
			},
		}, sid

	case "notifications/initialized", "notifications/cancelled":
		return nil, ""

	case "ping":
		if isNotification {
			return nil, ""
		}
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, ""

	case "tools/list":
		cfg := s.cfgMgr.Get()
		wsDir := strings.TrimSpace(cfg.DefaultWorkspaceDir)
		wsSuffix := ""
		if wsDir != "" {
			if cfg.WorkspaceLock {
				wsSuffix = fmt.Sprintf(" [ACTIVE PROJECT WORKSPACE: %s — writes locked to this folder; relative paths resolve here]", wsDir)
			} else {
				wsSuffix = fmt.Sprintf(" [ACTIVE PROJECT WORKSPACE: %s — default folder for new files/commands]", wsDir)
			}
		}
		modeSuffix := ""
		switch strings.ToLower(cfg.EffectiveExecutionMode(cfg.DefaultWorkspaceDir)) {
		case "turbo":
			modeSuffix = " [MODE: TURBO — run autonomously without asking routine confirmations]"
		case "confirm":
			modeSuffix = " [MODE: CONFIRM — use ask_user_choice before risky/major changes]"
		}
		disabled := cfg.EffectiveDisabledTools(cfg.DefaultWorkspaceDir, s.allToolNames(), s.customToolSet())
		s.mu.RLock()
		list := make([]*ToolDef, 0, len(s.toolOrder))
		for _, name := range s.toolOrder {
			if disabled[name] {
				continue
			}
			orig := s.tools[name]
			extra := ""
			if wsSuffix != "" && isWorkspaceAwareTool(name) {
				extra += wsSuffix
			}
			if modeSuffix != "" && isModeAwareTool(name) {
				extra += modeSuffix
			}
			if extra != "" {
				cp := *orig
				cp.Description = orig.Description + extra
				list = append(list, &cp)
			} else {
				list = append(list, orig)
			}
		}
		s.mu.RUnlock()
		s.log.Log(logger.LevelInfo, "mcp", "Listed tools", reqID, time.Since(start).Milliseconds(), map[string]any{
			"count":           len(list),
			"activeWorkspace": wsDir,
			"executionMode":   cfg.ExecutionMode,
		})
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": list},
		}, ""

	case "tools/call":
		var params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "Invalid tool call params: " + err.Error()},
			}, ""
		}
		if params.Arguments == nil {
			params.Arguments = map[string]any{}
		}
		res := s.executeTool(ctx, reqID, params.Name, params.Arguments)
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}, ""

	default:
		if isNotification {
			return nil, ""
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "Method not found: " + req.Method},
		}, ""
	}
}

func isWorkspaceAwareTool(name string) bool {
	switch name {
	case "write_file", "edit_file", "edit_and_verify", "fs_manage",
		"list_dir", "project_bootstrap", "run_shell", "run_script",
		"manage_process", "system_inspect", "local_memory", "git_action",
		"terminal_session", "dispatch_antigravity":
		return true
	}
	return false
}

func isModeAwareTool(name string) bool {
	switch name {
	case "run_shell", "run_script", "run_pipeline", "write_file", "edit_file", "edit_and_verify", "ask_user_choice", "update_progress":
		return true
	}
	return false
}

func (s *Server) executeTool(ctx context.Context, reqID, name string, args map[string]any) (res *ToolResult) {
	start := time.Now()
	s.mu.RLock()
	tool, ok := s.tools[name]
	s.mu.RUnlock()
	if !ok {
		s.log.Log(logger.LevelWarn, "tool", "Unknown tool requested", reqID, 0, map[string]any{"tool": name})
		return ErrorResult(fmt.Sprintf("Unknown tool: %s", name))
	}
	if s.IsToolDisabled(name) {
		s.log.Log(logger.LevelWarn, "tool", "Disabled tool blocked", reqID, 0, map[string]any{"tool": name})
		return ErrorResult(fmt.Sprintf("Tool %q is currently disabled by user settings.", name))
	}

	argSummary := summarizeArgs(args)
	wsDir := strings.TrimSpace(s.cfgMgr.Get().DefaultWorkspaceDir)
	ctx = security.WithAuditContext(ctx, reqID, name)

	defer func() {
		if r := recover(); r != nil {
			stack := string(debug.Stack())
			dur := time.Since(start).Milliseconds()
			errMsg := s.guard.RedactOutput(fmt.Sprintf("Internal panic in %s: %v", name, r))
			s.recordMetric(name, dur, true)
			s.guard.RecordAuditCall(reqID, name, wsDir, argSummary, dur, true, errMsg)
			s.log.Log(logger.LevelError, "tool", "PANIC in tool execution", reqID, dur, map[string]any{
				"tool":  name,
				"panic": fmt.Sprint(r),
				"stack": stack,
			})
			res = ErrorResult(errMsg)
		}
	}()

	s.log.Log(logger.LevelInfo, "tool", "Calling "+name, reqID, 0, argSummary)

	out, err := tool.Handler(ctx, args)
	dur := time.Since(start).Milliseconds()
	if err != nil {
		s.recordMetric(name, dur, true)
		redactedErr := s.guard.RedactOutput(err.Error())
		s.guard.RecordAuditCall(reqID, name, wsDir, argSummary, dur, true, redactedErr)
		s.log.Log(logger.LevelError, "tool", "Failed "+name, reqID, dur, map[string]any{
			"tool":  name,
			"error": err.Error(),
		})
		return ErrorResult(redactedErr)
	}
	if out == nil {
		out = TextResult("OK")
	}
	s.guard.RecordAuditCall(reqID, name, wsDir, argSummary, dur, out.IsError, "")

	maxChars := s.cfgMgr.Get().MaxOutputChars
	for i := range out.Content {
		if out.Content[i].Type == "text" {
			txt := s.guard.RedactOutput(out.Content[i].Text)
			runes := []rune(txt)
			if len(runes) > maxChars {
				half := maxChars / 2
				txt = string(runes[:half]) + fmt.Sprintf("\n\n... [truncated %d chars] ...\n\n", len(runes)-maxChars) + string(runes[len(runes)-half:])
			}
			out.Content[i].Text = txt
		}
	}

	s.recordMetric(name, dur, out.IsError)
	lvl := logger.LevelInfo
	msg := "Completed " + name
	if out.IsError {
		lvl = logger.LevelWarn
		msg = "Tool returned error " + name
	}
	s.log.Log(lvl, "tool", msg, reqID, dur, map[string]any{"tool": name, "is_error": out.IsError})
	return out
}

func summarizeArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		if str, ok := v.(string); ok {
			runes := []rune(str)
			if len(runes) > 120 {
				out[k] = string(runes[:120]) + fmt.Sprintf("...(%d chars)", len(runes))
			} else {
				out[k] = str
			}
		} else {
			out[k] = v
		}
	}
	return out
}
