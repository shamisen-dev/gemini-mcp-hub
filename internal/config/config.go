package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProjectPolicy defines per-project security & tool visibility overrides.
// Nil or empty fields inherit from the global Config.
type ProjectPolicy struct {
	Preset        string   `json:"preset,omitempty"`        // "" (inherit) | "writing" | "coding" | "full"
	ReadOnly      *bool    `json:"readOnly,omitempty"`      // overrides global ReadOnlyMode
	DisableShell  *bool    `json:"disableShell,omitempty"`  // overrides global DisableShell
	ExecutionMode string   `json:"executionMode,omitempty"` // "" (inherit) | "turbo" | "balanced" | "confirm"
	DisabledTools []string `json:"disabledTools,omitempty"` // extra disabled tools for this project
	AllowedTools  []string `json:"allowedTools,omitempty"`  // explicit enabled tools overriding global DisabledTools
	SafeCommands  []string `json:"safeCommands,omitempty"`  // extra safe command prefixes allowed in this project
}

type Config struct {
	Host                  string                   `json:"host"`
	Port                  int                      `json:"port"`
	AdminPort             int                      `json:"adminPort"`
	SecretPath            string                   `json:"secretPath"`
	RelayBaseURL          string                   `json:"relayBaseUrl"`
	RelayAdminToken       string                   `json:"relayAdminToken"`
	AllowedRoots          []string                 `json:"allowedRoots"`
	DefaultWorkspaceDir   string                   `json:"defaultWorkspaceDir"`
	WorkspaceLock         bool                     `json:"workspaceLock"`
	ExecutionMode         string                   `json:"executionMode"`
	AutoApproveWeb        bool                     `json:"autoApproveWeb"`
	UITheme               string                   `json:"uiTheme"`
	DisabledTools         []string                 `json:"disabledTools,omitempty"`
	ReadOnlyMode          bool                     `json:"readOnlyMode"`
	DisableShell          bool                     `json:"disableShell"`
	AllowWhitelistedShell bool                     `json:"allowWhitelistedShell"`
	SafeCommandWhitelist  []string                 `json:"safeCommandWhitelist,omitempty"`
	ProjectPolicies       map[string]ProjectPolicy `json:"projectPolicies,omitempty"`
	PublicCircuitOpen     bool                     `json:"publicCircuitOpen,omitempty"`
	PublicCircuitUntil    int64                    `json:"publicCircuitUntil,omitempty"`
	AutoCompressMedia     bool                     `json:"autoCompressMedia"`
	MediaCompressQuality  int                      `json:"mediaCompressQuality,omitempty"`
	UpdateRepo            string                   `json:"updateRepo,omitempty"`
	DisableNotifications  bool                     `json:"disableNotifications,omitempty"`
	AllowForegroundInput  bool                     `json:"allowForegroundInput"`
	SecretShield          bool                     `json:"secretShield"`
	PreventSleep          bool                     `json:"preventSleep"`
	AgyPath               string                   `json:"agyPath"`
	AgyDefaultModel       string                   `json:"agyDefaultModel"`
	ChromeDebugURL        string                   `json:"chromeDebugUrl"`
	BrowserBlockPrivate   bool                     `json:"browserBlockPrivate"`
	BrowserAllowedHosts   []string                 `json:"browserAllowedHosts,omitempty"`
	VisionAPIKey          string                   `json:"visionApiKey,omitempty"`
	VisionModel           string                   `json:"visionModel,omitempty"`
	LogDir                string                   `json:"logDir"`
	LogLevel              string                   `json:"logLevel"`
	LogMaxSizeMB          int                      `json:"logMaxSizeMB"`
	LogMaxBackups         int                      `json:"logMaxBackups"`
	MaxOutputChars        int                      `json:"maxOutputChars"`
}

func DefaultSafeCommands() []string {
	return []string{
		"git status",
		"git diff",
		"git log",
		"git show",
		"git branch",
		"git rev-parse",
		"go test",
		"go vet",
		"go version",
		"go list",
		"npm test",
		"pnpm test",
		"pytest",
		"cargo test",
		"cargo check",
	}
}

type Manager struct {
	mu      sync.RWMutex
	path    string
	dataDir string
	cfg     *Config
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func DefaultConfig(baseDir string) *Config {
	localAppData := os.Getenv("LOCALAPPDATA")
	defaultDir := filepath.Join(baseDir, "workspace")
	roots := []string{defaultDir}

	return &Config{
		Host:                  "127.0.0.1",
		Port:                  28790,
		AdminPort:             28791,
		SecretPath:            "/mcp-" + randomHex(16),
		RelayBaseURL:          "",
		RelayAdminToken:       "",
		AllowedRoots:          roots,
		DefaultWorkspaceDir:   defaultDir,
		WorkspaceLock:         true,
		ExecutionMode:         "balanced",
		AutoApproveWeb:        false,
		UITheme:               "windchime",
		ReadOnlyMode:          false,
		DisableShell:          true,
		AllowWhitelistedShell: true,
		SafeCommandWhitelist:  DefaultSafeCommands(),
		ProjectPolicies:       map[string]ProjectPolicy{},
		PublicCircuitOpen:     false,
		PublicCircuitUntil:    0,
		AutoCompressMedia:     true,
		MediaCompressQuality:  82,
		UpdateRepo:            "LOVE-Kumiko/gemini-mcp-hub",
		DisableNotifications:  false,
		AllowForegroundInput:  false,
		SecretShield:          true,
		PreventSleep:          false,
		AgyPath:               filepath.Join(localAppData, "agy", "bin", "agy.exe"),
		AgyDefaultModel:       "",
		ChromeDebugURL:        "http://127.0.0.1:9222",
		BrowserBlockPrivate:   true,
		VisionAPIKey:          "",
		VisionModel:           "gemini-2.5-flash",
		LogDir:                filepath.Join(baseDir, "logs"),
		LogLevel:              "info",
		LogMaxSizeMB:          5,
		LogMaxBackups:         5,
		MaxOutputChars:        32000,
	}
}

// ChromeDebugPort returns the TCP port from ChromeDebugURL, falling back to 9222.
func (c Config) ChromeDebugPort() int {
	u, err := url.Parse(strings.TrimSpace(c.ChromeDebugURL))
	if err == nil {
		if port, perr := strconv.Atoi(u.Port()); perr == nil && port > 0 && port <= 65535 {
			return port
		}
	}
	return 9222
}

func Load(configPath string) (*Manager, error) {
	absPath, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(absPath)
	cfg := DefaultConfig(baseDir)

	if data, err := os.ReadFile(absPath); err == nil {
		trimmed := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
		if err := json.Unmarshal([]byte(trimmed), cfg); err != nil {
			return nil, err
		}
	} else if os.IsNotExist(err) {
		if err := os.MkdirAll(baseDir, 0o755); err != nil {
			return nil, err
		}
		if b, err := json.MarshalIndent(cfg, "", "  "); err == nil {
			_ = os.WriteFile(absPath, b, 0o600)
		}
	} else {
		return nil, err
	}

	normalize(cfg, baseDir)
	if strings.TrimSpace(cfg.DefaultWorkspaceDir) != "" {
		if err := os.MkdirAll(cfg.DefaultWorkspaceDir, 0o755); err != nil {
			return nil, err
		}
	}
	return &Manager{
		path:    absPath,
		dataDir: baseDir,
		cfg:     cfg,
	}, nil
}

func normalize(cfg *Config, baseDir string) {
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port <= 0 {
		cfg.Port = 28790
	}
	if cfg.AdminPort <= 0 {
		cfg.AdminPort = cfg.Port + 1
	}
	if !strings.HasPrefix(cfg.SecretPath, "/") {
		cfg.SecretPath = "/" + cfg.SecretPath
	}
	if cfg.LogDir == "" {
		cfg.LogDir = filepath.Join(baseDir, "logs")
	} else if !filepath.IsAbs(cfg.LogDir) {
		cfg.LogDir = filepath.Join(baseDir, cfg.LogDir)
	}
	if cfg.LogLevel == "" {
		cfg.LogLevel = "info"
	}
	if cfg.LogMaxSizeMB <= 0 {
		cfg.LogMaxSizeMB = 5
	}
	if cfg.LogMaxBackups <= 0 {
		cfg.LogMaxBackups = 5
	}
	if cfg.MaxOutputChars <= 0 {
		cfg.MaxOutputChars = 32000
	}
	if cfg.ChromeDebugURL == "" {
		cfg.ChromeDebugURL = "http://127.0.0.1:9222"
	}
	if cfg.VisionModel == "" {
		cfg.VisionModel = "gemini-2.5-flash"
	}
	switch strings.ToLower(strings.TrimSpace(cfg.ExecutionMode)) {
	case "turbo", "balanced", "confirm":
		cfg.ExecutionMode = strings.ToLower(strings.TrimSpace(cfg.ExecutionMode))
	default:
		cfg.ExecutionMode = "balanced"
	}
	switch strings.ToLower(strings.TrimSpace(cfg.UITheme)) {
	case "ukiyo", "mincho", "stained", "manga", "windchime", "ramune", "station":
		cfg.UITheme = strings.ToLower(strings.TrimSpace(cfg.UITheme))
	default:
		cfg.UITheme = "windchime"
	}
	cfg.RelayBaseURL = strings.TrimRight(strings.TrimSpace(cfg.RelayBaseURL), "/")
	if len(cfg.BrowserAllowedHosts) > 0 {
		seenHosts := make(map[string]struct{}, len(cfg.BrowserAllowedHosts))
		cleanHosts := make([]string, 0, len(cfg.BrowserAllowedHosts))
		for _, h := range cfg.BrowserAllowedHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" {
				continue
			}
			if _, ok := seenHosts[h]; ok {
				continue
			}
			seenHosts[h] = struct{}{}
			cleanHosts = append(cleanHosts, h)
		}
		cfg.BrowserAllowedHosts = cleanHosts
	}
	if len(cfg.DisabledTools) > 0 {
		seen := make(map[string]struct{}, len(cfg.DisabledTools))
		clean := make([]string, 0, len(cfg.DisabledTools))
		for _, t := range cfg.DisabledTools {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			clean = append(clean, t)
		}
		cfg.DisabledTools = clean
	}
	if len(cfg.SafeCommandWhitelist) > 0 {
		seenCmd := make(map[string]struct{}, len(cfg.SafeCommandWhitelist))
		cleanCmd := make([]string, 0, len(cfg.SafeCommandWhitelist))
		for _, sc := range cfg.SafeCommandWhitelist {
			sc = strings.Join(strings.Fields(strings.TrimSpace(sc)), " ")
			if sc == "" {
				continue
			}
			low := strings.ToLower(sc)
			if _, ok := seenCmd[low]; ok {
				continue
			}
			seenCmd[low] = struct{}{}
			cleanCmd = append(cleanCmd, sc)
		}
		cfg.SafeCommandWhitelist = cleanCmd
	}
	if cfg.MediaCompressQuality <= 0 || cfg.MediaCompressQuality > 100 {
		cfg.MediaCompressQuality = 82
	}
	if strings.TrimSpace(cfg.UpdateRepo) == "" {
		cfg.UpdateRepo = "LOVE-Kumiko/gemini-mcp-hub"
	}
	if cfg.ProjectPolicies == nil {
		cfg.ProjectPolicies = map[string]ProjectPolicy{}
	}
	// Auto-clear expired timed circuit breaker
	if cfg.PublicCircuitOpen && cfg.PublicCircuitUntil > 0 && time.Now().Unix() >= cfg.PublicCircuitUntil {
		cfg.PublicCircuitOpen = false
		cfg.PublicCircuitUntil = 0
	}
}

func cloneProjectPolicy(p ProjectPolicy) ProjectPolicy {
	cp := ProjectPolicy{
		Preset:        p.Preset,
		ExecutionMode: p.ExecutionMode,
		DisabledTools: append([]string(nil), p.DisabledTools...),
		AllowedTools:  append([]string(nil), p.AllowedTools...),
		SafeCommands:  append([]string(nil), p.SafeCommands...),
	}
	if p.ReadOnly != nil {
		v := *p.ReadOnly
		cp.ReadOnly = &v
	}
	if p.DisableShell != nil {
		v := *p.DisableShell
		cp.DisableShell = &v
	}
	return cp
}

func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := *m.cfg
	cp.AllowedRoots = append([]string(nil), m.cfg.AllowedRoots...)
	cp.DisabledTools = append([]string(nil), m.cfg.DisabledTools...)
	cp.BrowserAllowedHosts = append([]string(nil), m.cfg.BrowserAllowedHosts...)
	cp.SafeCommandWhitelist = append([]string(nil), m.cfg.SafeCommandWhitelist...)
	if len(m.cfg.ProjectPolicies) > 0 {
		cp.ProjectPolicies = make(map[string]ProjectPolicy, len(m.cfg.ProjectPolicies))
		for k, v := range m.cfg.ProjectPolicies {
			cp.ProjectPolicies[k] = cloneProjectPolicy(v)
		}
	} else {
		cp.ProjectPolicies = map[string]ProjectPolicy{}
	}
	return cp
}

// IsPublicCircuitActive returns true when the public relay circuit breaker is currently open.
func (c Config) IsPublicCircuitActive() bool {
	if !c.PublicCircuitOpen {
		return false
	}
	if c.PublicCircuitUntil > 0 && time.Now().Unix() >= c.PublicCircuitUntil {
		return false
	}
	return true
}

// PolicyForPath finds the most specific per-project policy matching targetPath
// (falling back to DefaultWorkspaceDir when targetPath is empty).
func (c Config) PolicyForPath(targetPath string) *ProjectPolicy {
	if len(c.ProjectPolicies) == 0 {
		return nil
	}
	p := strings.TrimSpace(targetPath)
	if p == "" {
		p = strings.TrimSpace(c.DefaultWorkspaceDir)
	}
	if p == "" {
		return nil
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	cleanTarget := strings.ToLower(filepath.Clean(p))
	var best *ProjectPolicy
	bestLen := -1
	for rawRoot, pol := range c.ProjectPolicies {
		r := strings.TrimSpace(rawRoot)
		if r == "" {
			continue
		}
		if absR, err := filepath.Abs(r); err == nil {
			r = absR
		}
		cleanRoot := strings.ToLower(filepath.Clean(r))
		if cleanTarget == cleanRoot || strings.HasPrefix(cleanTarget, cleanRoot+string(os.PathSeparator)) {
			if len(cleanRoot) > bestLen {
				bestLen = len(cleanRoot)
				cp := cloneProjectPolicy(pol)
				best = &cp
			}
		}
	}
	return best
}

func (c Config) EffectiveReadOnly(targetPath string) bool {
	if pol := c.PolicyForPath(targetPath); pol != nil && pol.ReadOnly != nil {
		return *pol.ReadOnly
	}
	return c.ReadOnlyMode
}

func (c Config) EffectiveDisableShell(targetPath string) bool {
	if pol := c.PolicyForPath(targetPath); pol != nil && pol.DisableShell != nil {
		return *pol.DisableShell
	}
	return c.DisableShell
}

func (c Config) EffectiveExecutionMode(targetPath string) string {
	if pol := c.PolicyForPath(targetPath); pol != nil {
		switch strings.ToLower(strings.TrimSpace(pol.ExecutionMode)) {
		case "turbo", "balanced", "confirm":
			return strings.ToLower(strings.TrimSpace(pol.ExecutionMode))
		}
	}
	return c.ExecutionMode
}

func (c Config) EffectiveSafeCommands(targetPath string) []string {
	out := append([]string(nil), c.SafeCommandWhitelist...)
	if pol := c.PolicyForPath(targetPath); pol != nil && len(pol.SafeCommands) > 0 {
		out = append(out, pol.SafeCommands...)
	}
	return out
}

// PresetDisabledTools computes the disabled tool map for a named preset ("writing", "coding", "full").
func PresetDisabledTools(preset string, allToolNames []string, customTools map[string]bool) map[string]bool {
	disabled := map[string]bool{}
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "writing":
		allowed := map[string]bool{
			"read_file": true, "write_file": true, "edit_file": true,
			"find_files": true, "grep_search": true, "bm25_search": true,
			"local_memory": true, "undo_last_edit": true,
		}
		for _, name := range allToolNames {
			if (customTools != nil && customTools[name]) || allowed[name] {
				continue
			}
			disabled[name] = true
		}
	case "coding":
		for _, name := range allToolNames {
			switch name {
			case "desktop_input", "desktop_clipboard", "window_control", "sandbox_desktop", "browser_control", "preview_media":
				disabled[name] = true
			}
		}
	}
	return disabled
}

// EffectiveDisabledTools resolves per-project tool visibility on top of global DisabledTools.
func (c Config) EffectiveDisabledTools(targetPath string, allToolNames []string, customTools map[string]bool) map[string]bool {
	disabled := make(map[string]bool, len(c.DisabledTools))
	for _, d := range c.DisabledTools {
		disabled[d] = true
	}
	pol := c.PolicyForPath(targetPath)
	if pol == nil {
		return disabled
	}
	if p := strings.ToLower(strings.TrimSpace(pol.Preset)); p == "writing" || p == "coding" || p == "full" {
		for k, v := range PresetDisabledTools(p, allToolNames, customTools) {
			if v {
				disabled[k] = true
			}
		}
	}
	for _, d := range pol.DisabledTools {
		d = strings.TrimSpace(d)
		if d != "" {
			disabled[d] = true
		}
	}
	for _, a := range pol.AllowedTools {
		a = strings.TrimSpace(a)
		if a != "" {
			delete(disabled, a)
		}
	}
	return disabled
}

func (m *Manager) DataDir() string {
	return m.dataDir
}

func (m *Manager) Path() string {
	return m.path
}

func (m *Manager) Update(fn func(c *Config)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m.cfg)
	normalize(m.cfg, m.dataDir)
	b, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

func (c Config) PermanentEndpointURL() string {
	if c.RelayBaseURL == "" {
		return ""
	}
	return c.RelayBaseURL + c.SecretPath
}

func (c Config) MaskedEndpointURL() string {
	u := c.PermanentEndpointURL()
	if u == "" {
		return ""
	}
	if idx := strings.Index(u, "/mcp-"); idx >= 0 && len(u) > idx+9 {
		return u[:idx+9] + "****"
	}
	return u
}
