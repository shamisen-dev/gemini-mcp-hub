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
)

type Config struct {
	Host                string   `json:"host"`
	Port                int      `json:"port"`
	AdminPort           int      `json:"adminPort"`
	SecretPath          string   `json:"secretPath"`
	RelayBaseURL        string   `json:"relayBaseUrl"`
	RelayAdminToken     string   `json:"relayAdminToken"`
	AllowedRoots         []string `json:"allowedRoots"`
	DefaultWorkspaceDir  string   `json:"defaultWorkspaceDir"`
	WorkspaceLock        bool     `json:"workspaceLock"`
	ExecutionMode        string   `json:"executionMode"`
	AutoApproveWeb       bool     `json:"autoApproveWeb"`
	UITheme              string   `json:"uiTheme"`
	DisabledTools        []string `json:"disabledTools,omitempty"`
	ReadOnlyMode         bool     `json:"readOnlyMode"`
	DisableShell         bool     `json:"disableShell"`
	DisableNotifications bool     `json:"disableNotifications,omitempty"`
	AllowForegroundInput bool     `json:"allowForegroundInput"`
	SecretShield         bool     `json:"secretShield"`
	PreventSleep        bool     `json:"preventSleep"`
	AgyPath             string   `json:"agyPath"`
	AgyDefaultModel     string   `json:"agyDefaultModel"`
	ChromeDebugURL      string   `json:"chromeDebugUrl"`
	BrowserBlockPrivate bool     `json:"browserBlockPrivate"`
	BrowserAllowedHosts []string `json:"browserAllowedHosts,omitempty"`
	VisionAPIKey        string   `json:"visionApiKey,omitempty"`
	VisionModel         string   `json:"visionModel,omitempty"`
	LogDir              string   `json:"logDir"`
	LogLevel            string   `json:"logLevel"`
	LogMaxSizeMB        int      `json:"logMaxSizeMB"`
	LogMaxBackups       int      `json:"logMaxBackups"`
	MaxOutputChars      int      `json:"maxOutputChars"`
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
		Host:                "127.0.0.1",
		Port:                28790,
		AdminPort:           28791,
		SecretPath:          "/mcp-" + randomHex(16),
		RelayBaseURL:        "",
		RelayAdminToken:     "",
		AllowedRoots:         roots,
		DefaultWorkspaceDir:  defaultDir,
		WorkspaceLock:        true,
		ExecutionMode:        "balanced",
		AutoApproveWeb:       false,
		UITheme:              "windchime",
		ReadOnlyMode:         false,
		DisableShell:         true,
		DisableNotifications: false,
		AllowForegroundInput: false,
		SecretShield:         true,
		PreventSleep:        false,
		AgyPath:             filepath.Join(localAppData, "agy", "bin", "agy.exe"),
		AgyDefaultModel:     "",
		ChromeDebugURL:      "http://127.0.0.1:9222",
		BrowserBlockPrivate: true,
		VisionAPIKey:        "",
		VisionModel:         "gemini-2.5-flash",
		LogDir:              filepath.Join(baseDir, "logs"),
		LogLevel:            "info",
		LogMaxSizeMB:        5,
		LogMaxBackups:       5,
		MaxOutputChars:      32000,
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
}

func (m *Manager) Get() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := *m.cfg
	cp.AllowedRoots = append([]string(nil), m.cfg.AllowedRoots...)
	cp.DisabledTools = append([]string(nil), m.cfg.DisabledTools...)
	cp.BrowserAllowedHosts = append([]string(nil), m.cfg.BrowserAllowedHosts...)
	return cp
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
