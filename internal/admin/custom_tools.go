package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/mcp"
)

type CustomToolParam struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // string | number | boolean
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type CustomToolSpec struct {
	Name        string            `json:"name"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description"`
	Runner      string            `json:"runner"` // powershell | cmd | http
	Command     string            `json:"command"`
	HTTPMethod  string            `json:"httpMethod,omitempty"`
	HTTPHeaders map[string]string `json:"httpHeaders,omitempty"`
	HTTPBody    string            `json:"httpBody,omitempty"`
	WorkDir     string            `json:"workDir,omitempty"`
	TimeoutSec  int               `json:"timeoutSec,omitempty"`
	ReadOnly    bool              `json:"readOnly,omitempty"`
	Params      []CustomToolParam `json:"params"`
	UpdatedAt   string            `json:"updatedAt,omitempty"`
}

type customToolStore struct {
	mu   sync.RWMutex
	path string
	list []CustomToolSpec
}

var customToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,47}$`)
var customParamNameRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,31}$`)

func newCustomToolStore(dataDir string) *customToolStore {
	s := &customToolStore{
		path: filepath.Join(dataDir, "custom-tools.json"),
		list: []CustomToolSpec{},
	}
	s.load()
	return s
}

func (cs *customToolStore) load() {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	raw, err := os.ReadFile(cs.path)
	if err != nil {
		return
	}
	var parsed []CustomToolSpec
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return
	}
	if parsed == nil {
		parsed = []CustomToolSpec{}
	}
	cs.list = parsed
}

func (cs *customToolStore) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(cs.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cs.list, "", "  ")
	if err != nil {
		return err
	}
	tmp := cs.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cs.path)
}

func (cs *customToolStore) snapshot() []CustomToolSpec {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]CustomToolSpec, len(cs.list))
	copy(out, cs.list)
	return out
}

func (cs *customToolStore) getMap() map[string]CustomToolSpec {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	m := make(map[string]CustomToolSpec, len(cs.list))
	for _, item := range cs.list {
		m[item.Name] = item
	}
	return m
}

func normalizeCustomToolSpec(spec CustomToolSpec) (CustomToolSpec, error) {
	spec.Name = strings.ToLower(strings.TrimSpace(spec.Name))
	if !customToolNameRe.MatchString(spec.Name) {
		return spec, errors.New("工具名需为 2~48 位小写字母、数字或下划线，且以字母开头（如 my_deploy）")
	}
	spec.Title = strings.TrimSpace(spec.Title)
	spec.Description = strings.TrimSpace(spec.Description)
	if spec.Description == "" {
		return spec, errors.New("请填写工具说明（用于告诉 Gemini 何时调用该工具）")
	}
	spec.Runner = strings.ToLower(strings.TrimSpace(spec.Runner))
	switch spec.Runner {
	case "powershell", "cmd", "http":
	default:
		spec.Runner = "powershell"
	}
	spec.Command = strings.TrimSpace(spec.Command)
	if spec.Command == "" {
		if spec.Runner == "http" {
			return spec, errors.New("请填写请求 URL")
		}
		return spec, errors.New("请填写要执行的命令或脚本")
	}
	if spec.Runner == "http" {
		m := strings.ToUpper(strings.TrimSpace(spec.HTTPMethod))
		switch m {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
			spec.HTTPMethod = m
		default:
			spec.HTTPMethod = "GET"
		}
	}
	if spec.TimeoutSec <= 0 {
		spec.TimeoutSec = 30
	}
	if spec.TimeoutSec > 180 {
		spec.TimeoutSec = 180
	}
	spec.WorkDir = strings.TrimSpace(spec.WorkDir)
	cleanParams := make([]CustomToolParam, 0, len(spec.Params))
	seen := map[string]bool{}
	for _, p := range spec.Params {
		p.Name = strings.TrimSpace(p.Name)
		if p.Name == "" {
			continue
		}
		if !customParamNameRe.MatchString(p.Name) {
			return spec, fmt.Errorf("参数名 %q 格式无效（仅支持字母、数字、下划线）", p.Name)
		}
		if seen[p.Name] {
			continue
		}
		seen[p.Name] = true
		switch strings.ToLower(strings.TrimSpace(p.Type)) {
		case "number", "boolean", "string":
			p.Type = strings.ToLower(strings.TrimSpace(p.Type))
		default:
			p.Type = "string"
		}
		p.Description = strings.TrimSpace(p.Description)
		cleanParams = append(cleanParams, p)
	}
	spec.Params = cleanParams
	spec.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
	return spec, nil
}

func renderTemplate(tmpl string, args map[string]any) string {
	out := tmpl
	for k, v := range args {
		placeholder := "{{" + k + "}}"
		out = strings.ReplaceAll(out, placeholder, fmt.Sprint(v))
	}
	return out
}

func (a *Server) buildCustomToolDef(spec CustomToolSpec) *mcp.ToolDef {
	props := map[string]any{}
	req := []string{}
	for _, p := range spec.Params {
		props[p.Name] = map[string]any{
			"type":        p.Type,
			"description": p.Description,
		}
		if p.Required {
			req = append(req, p.Name)
		}
	}
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(req) > 0 {
		schema["required"] = req
	}
	title := spec.Title
	if title == "" {
		title = spec.Name
	}
	captured := spec
	return &mcp.ToolDef{
		Name:        captured.Name,
		Description: captured.Description,
		InputSchema: schema,
		Annotations: mcp.ToolAnnotations{
			Title:           title,
			ReadOnlyHint:    captured.ReadOnly,
			DestructiveHint: !captured.ReadOnly,
		},
		IsCustom: true,
		Handler: func(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
			return a.runCustomTool(ctx, captured, args)
		},
	}
}

func (a *Server) registerAllCustomTools() {
	if a.customTools == nil || a.mcpSrv == nil {
		return
	}
	for _, spec := range a.customTools.snapshot() {
		a.mcpSrv.Register(a.buildCustomToolDef(spec))
	}
}

func (a *Server) runCustomTool(ctx context.Context, spec CustomToolSpec, args map[string]any) (*mcp.ToolResult, error) {
	for _, p := range spec.Params {
		if p.Required {
			v, ok := args[p.Name]
			if !ok || strings.TrimSpace(fmt.Sprint(v)) == "" {
				return mcp.ErrorResult(fmt.Sprintf("缺少必填参数：%s", p.Name)), nil
			}
		}
	}
	timeout := time.Duration(spec.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cfg := a.cfgMgr.Get()

	if spec.Runner == "http" {
		if cfg.ReadOnlyMode && spec.HTTPMethod != http.MethodGet && spec.HTTPMethod != http.MethodHead {
			return mcp.ErrorResult("当前已开启「只读模式」，自定义 HTTP 工具仅允许 GET/HEAD 请求"), nil
		}
		targetURL := renderTemplate(spec.Command, args)
		if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
			return mcp.ErrorResult("HTTP 工具 URL 必须以 http:// 或 https:// 开头"), nil
		}
		var bodyReader io.Reader
		if strings.TrimSpace(spec.HTTPBody) != "" {
			bodyReader = strings.NewReader(renderTemplate(spec.HTTPBody, args))
		}
		req, err := http.NewRequestWithContext(runCtx, spec.HTTPMethod, targetURL, bodyReader)
		if err != nil {
			return mcp.ErrorResult("构造 HTTP 请求失败：" + err.Error()), nil
		}
		for hk, hv := range spec.HTTPHeaders {
			req.Header.Set(hk, renderTemplate(hv, args))
		}
		if bodyReader != nil && req.Header.Get("Content-Type") == "" {
			req.Header.Set("Content-Type", "application/json")
		}
		client := &http.Client{Timeout: timeout}
		resp, err := client.Do(req)
		if err != nil {
			return mcp.ErrorResult("HTTP 请求失败：" + err.Error()), nil
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		txt := fmt.Sprintf("HTTP %d %s\n\n%s", resp.StatusCode, resp.Status, a.guard.RedactOutput(string(raw)))
		res := mcp.TextResult(strings.TrimSpace(txt))
		if resp.StatusCode >= 400 {
			res.IsError = true
		}
		return res, nil
	}

	if cfg.ReadOnlyMode {
		return mcp.ErrorResult("当前已开启「只读模式」，自定义脚本工具已暂停执行"), nil
	}
	if cfg.DisableShell {
		return mcp.ErrorResult("当前已开启「禁用终端命令」，自定义脚本工具已暂停执行"), nil
	}

	rendered := renderTemplate(spec.Command, args)
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		if spec.Runner == "cmd" {
			cmd = exec.CommandContext(runCtx, "cmd.exe", "/C", rendered)
		} else {
			psScript := "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; " + rendered
			cmd = exec.CommandContext(runCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", psScript)
		}
		hideAdminCmd(cmd)
	} else {
		cmd = exec.CommandContext(runCtx, "sh", "-c", rendered)
	}

	workDir := spec.WorkDir
	if workDir == "" {
		workDir = cfg.DefaultWorkspaceDir
	}
	if workDir != "" {
		resolvedDir, err := a.guard.ResolvePath(workDir, false)
		if err != nil {
			return mcp.ErrorResult("工作目录被安全策略拒绝：" + err.Error()), nil
		}
		if fi, err := os.Stat(resolvedDir); err == nil {
			if !fi.IsDir() {
				return mcp.ErrorResult("工作目录不是文件夹：" + resolvedDir), nil
			}
			cmd.Dir = resolvedDir
		} else {
			return mcp.ErrorResult("工作目录不存在：" + resolvedDir), nil
		}
	}

	env := os.Environ()
	for k, v := range args {
		env = append(env, "GMH_PARAM_"+strings.ToUpper(k)+"="+fmt.Sprint(v))
	}
	cmd.Env = env

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := strings.TrimSpace(a.guard.RedactOutput(buf.String()))
	if err != nil {
		if out == "" {
			out = err.Error()
		} else {
			out = out + "\n\n[Exit Error] " + err.Error()
		}
		return mcp.ErrorResult(out), nil
	}
	if out == "" {
		out = "(执行完成，无标准输出)"
	}
	return mcp.TextResult(out), nil
}

func (a *Server) handleToolToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	err := a.cfgMgr.Update(func(c *config.Config) {
		next := make([]string, 0, len(c.DisabledTools)+1)
		for _, d := range c.DisabledTools {
			if d != name {
				next = append(next, d)
			}
		}
		if !body.Enabled {
			next = append(next, name)
		}
		c.DisabledTools = next
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "name": name, "enabled": body.Enabled, "toolCount": a.mcpSrv.ToolCount()})
}

func (a *Server) handleCustomToolSave(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		OriginalName string `json:"originalName,omitempty"`
		CustomToolSpec
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	spec, err := normalizeCustomToolSpec(body.CustomToolSpec)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Prevent overwriting built-in native tools
	for _, existing := range a.mcpSrv.ListTools() {
		if existing.Name == spec.Name && !existing.IsCustom {
			http.Error(w, fmt.Sprintf("名称 %q 与内置原生工具冲突，请换一个自定义名称", spec.Name), http.StatusConflict)
			return
		}
	}

	origName := strings.ToLower(strings.TrimSpace(body.OriginalName))
	a.customTools.mu.Lock()
	replaced := false
	next := make([]CustomToolSpec, 0, len(a.customTools.list)+1)
	for _, item := range a.customTools.list {
		if item.Name == spec.Name || (origName != "" && item.Name == origName) {
			if !replaced {
				next = append(next, spec)
				replaced = true
			}
			continue
		}
		next = append(next, item)
	}
	if !replaced {
		next = append(next, spec)
	}
	a.customTools.list = next
	saveErr := a.customTools.saveLocked()
	a.customTools.mu.Unlock()
	if saveErr != nil {
		http.Error(w, saveErr.Error(), http.StatusInternalServerError)
		return
	}

	if origName != "" && origName != spec.Name {
		a.mcpSrv.Unregister(origName)
	}
	a.mcpSrv.Register(a.buildCustomToolDef(spec))
	writeJSON(w, map[string]any{"ok": true, "spec": spec, "toolCount": a.mcpSrv.ToolCount()})
}

func (a *Server) handleCustomToolDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.ToLower(strings.TrimSpace(body.Name))
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}

	a.customTools.mu.Lock()
	found := false
	next := make([]CustomToolSpec, 0, len(a.customTools.list))
	for _, item := range a.customTools.list {
		if item.Name == name {
			found = true
			continue
		}
		next = append(next, item)
	}
	a.customTools.list = next
	var saveErr error
	if found {
		saveErr = a.customTools.saveLocked()
	}
	a.customTools.mu.Unlock()
	if !found {
		http.Error(w, "只能删除用户自定义工具，内置原生工具可通过开关停用", http.StatusBadRequest)
		return
	}
	if saveErr != nil {
		http.Error(w, saveErr.Error(), http.StatusInternalServerError)
		return
	}
	a.mcpSrv.Unregister(name)
	writeJSON(w, map[string]any{"ok": true, "toolCount": a.mcpSrv.ToolCount()})
}

func (a *Server) handleCustomToolTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	start := time.Now()
	res := a.mcpSrv.CallToolInternal(r.Context(), name, body.Args)
	var parts []string
	if res != nil {
		for _, c := range res.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}
	writeJSON(w, map[string]any{
		"ok":      res == nil || !res.IsError,
		"isError": res != nil && res.IsError,
		"output":  strings.Join(parts, "\n"),
		"durMs":   time.Since(start).Milliseconds(),
	})
}
