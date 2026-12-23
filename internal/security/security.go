package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gemini-mcp-hub/internal/config"
)

type Guard struct {
	cfgMgr        *config.Manager
	checkpointDir string
	trashDir      string
	mu            sync.Mutex
	cpSeq         atomic.Uint64
}

type Checkpoint struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	Path      string `json:"path"`
	Action    string `json:"action"`
	Existed   bool   `json:"existed"`
	SHA256    string `json:"sha256,omitempty"`
	Backup    string `json:"backup,omitempty"`
}

var sensitiveDirSegments = []string{
	".ssh",
	".aws",
	".gnupg",
	".kube",
	".azure",
}

var sensitiveBrowserFiles = []string{
	"login data",
	"login data for account",
	"cookies",
	"local state",
	"web data",
	"logins.json",
	"key4.db",
	"cookies.sqlite",
}

var secretOutputPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AIza[0-9A-Za-z\-_]{35}`),
	regexp.MustCompile(`sk-[A-Za-z0-9\-_]{24,}`),
	regexp.MustCompile(`ghp_[A-Za-z0-9]{36}`),
	regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]+?-----END [A-Z ]*PRIVATE KEY-----`),
}

func NewGuard(cfgMgr *config.Manager) *Guard {
	base := cfgMgr.DataDir()
	cpDir := filepath.Join(base, "checkpoints")
	trDir := filepath.Join(base, "trash")
	_ = os.MkdirAll(cpDir, 0o755)
	_ = os.MkdirAll(trDir, 0o755)
	return &Guard{
		cfgMgr:        cfgMgr,
		checkpointDir: cpDir,
		trashDir:      trDir,
	}
}

func (g *Guard) TrashDir() string {
	return g.trashDir
}

func (g *Guard) RedactOutput(s string) string {
	cfg := g.cfgMgr.Get()
	if !cfg.SecretShield || s == "" {
		return s
	}
	out := s
	for _, re := range secretOutputPatterns {
		out = re.ReplaceAllString(out, "[REDACTED_BY_SECRET_SHIELD]")
	}
	if cfg.RelayAdminToken != "" {
		out = strings.ReplaceAll(out, cfg.RelayAdminToken, "[REDACTED_RELAY_TOKEN]")
	}
	if cfg.VisionAPIKey != "" {
		out = strings.ReplaceAll(out, cfg.VisionAPIKey, "[REDACTED_VISION_KEY]")
	}
	if len(cfg.SecretPath) > 8 {
		out = strings.ReplaceAll(out, cfg.SecretPath, "/mcp-****")
	}
	return out
}

func (g *Guard) ResolvePath(raw string, requireWrite bool) (string, error) {
	cfg := g.cfgMgr.Get()
	if requireWrite && cfg.ReadOnlyMode {
		return "", errors.New("write blocked: server is in readOnlyMode")
	}
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("path is required")
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `\\`) {
		return "", errors.New("UNC/device paths are blocked for security")
	}
	if strings.Contains(p, "::$") {
		return "", errors.New("NTFS alternate data streams are blocked")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cfg.DefaultWorkspaceDir, p)
	}
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", fmt.Errorf("invalid path: %w", err)
	}

	// Resolve symlinks on existing target or nearest existing ancestor
	resolved := resolveNearestSymlink(abs)

	// Block hub's own config.json (contains secrets) — resolve both symlinks and Windows 8.3 short paths
	cfgAbs, _ := filepath.Abs(g.cfgMgr.Path())
	cfgRes := resolveNearestSymlink(cfgAbs)
	for _, blockedCfg := range []string{cfgAbs, cfgRes} {
		if blockedCfg != "" && (strings.EqualFold(resolved, blockedCfg) || strings.HasPrefix(strings.ToLower(resolved), strings.ToLower(blockedCfg)+".")) {
			return "", errors.New("access to hub config.json is blocked for security")
		}
	}

	lower := strings.ToLower(filepath.ToSlash(resolved))
	if isSensitivePath(lower) {
		return "", fmt.Errorf("access to sensitive path is blocked: %s", raw)
	}

	allowed := false
	for _, root := range cfg.AllowedRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		rAbs, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		rRes := resolveNearestSymlink(rAbs)
		if isWithinDir(resolved, rRes) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("path %q is outside allowedRoots (%v)", resolved, cfg.AllowedRoots)
	}
	if requireWrite && cfg.WorkspaceLock && strings.TrimSpace(cfg.DefaultWorkspaceDir) != "" {
		wsAbs, err := filepath.Abs(filepath.Clean(cfg.DefaultWorkspaceDir))
		if err == nil {
			wsRes := resolveNearestSymlink(wsAbs)
			if !isWithinDir(resolved, wsRes) {
				return "", fmt.Errorf("write blocked by Active Project Workspace Lock: active workspace is %q, but requested path is %q. Create/edit files inside %q (or pass a relative path such as \"main.go\" which automatically resolves into the active workspace). If the user explicitly asked for a different folder, ask them to switch projects or turn off workspace lock in the sidebar.", wsAbs, resolved, wsAbs)
			}
		}
	}
	return resolved, nil
}

func resolveNearestSymlink(abs string) string {
	cur := abs
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func isWithinDir(target, root string) bool {
	t := strings.ToLower(filepath.Clean(target))
	r := strings.ToLower(filepath.Clean(root))
	if t == r {
		return true
	}
	if !strings.HasSuffix(r, string(os.PathSeparator)) {
		r += string(os.PathSeparator)
	}
	return strings.HasPrefix(t, r)
}

func isSensitivePath(lowerSlashPath string) bool {
	segments := strings.Split(lowerSlashPath, "/")
	for _, seg := range segments {
		for _, blocked := range sensitiveDirSegments {
			if seg == blocked {
				return true
			}
		}
	}
	if strings.Contains(lowerSlashPath, "/.gemini/oauth_creds.json") {
		return true
	}
	if strings.HasSuffix(lowerSlashPath, "/.docker/config.json") {
		return true
	}
	browserDir := strings.Contains(lowerSlashPath, "/google/chrome/user data/") ||
		strings.Contains(lowerSlashPath, "/microsoft/edge/user data/") ||
		strings.Contains(lowerSlashPath, "/chromium/user data/") ||
		strings.Contains(lowerSlashPath, "/bravesoftware/brave-browser/user data/") ||
		strings.Contains(lowerSlashPath, "/google-chrome/") ||
		strings.Contains(lowerSlashPath, "/microsoft-edge/") ||
		strings.Contains(lowerSlashPath, "/brave-browser/") ||
		strings.Contains(lowerSlashPath, "/mozilla/firefox/")
	if browserDir && len(segments) > 0 {
		base := segments[len(segments)-1]
		for _, blocked := range sensitiveBrowserFiles {
			if base == blocked {
				return true
			}
		}
	}
	return false
}

func (g *Guard) CreateCheckpoint(targetPath, action string) (*Checkpoint, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	seq := g.cpSeq.Add(1) % 10000
	id := fmt.Sprintf("cp-%s-%03d-%04d", now.Format("20060102-150405"), now.Nanosecond()/1e6, seq)
	cp := &Checkpoint{
		ID:        id,
		Timestamp: now.Format(time.RFC3339),
		Path:      targetPath,
		Action:    action,
	}

	if data, err := os.ReadFile(targetPath); err == nil {
		cp.Existed = true
		sum := sha256.Sum256(data)
		cp.SHA256 = hex.EncodeToString(sum[:])
		bakName := id + ".bak"
		bakPath := filepath.Join(g.checkpointDir, bakName)
		if err := os.WriteFile(bakPath, data, 0o600); err != nil {
			return nil, err
		}
		cp.Backup = bakName
	}

	metaBytes, _ := json.MarshalIndent(cp, "", "  ")
	if err := os.WriteFile(filepath.Join(g.checkpointDir, id+".json"), metaBytes, 0o600); err != nil {
		return nil, err
	}
	g.pruneCheckpoints(100)
	return cp, nil
}

func (g *Guard) pruneCheckpoints(keep int) {
	entries, err := os.ReadDir(g.checkpointDir)
	if err != nil {
		return
	}
	var metas []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			metas = append(metas, e.Name())
		}
	}
	if len(metas) <= keep {
		return
	}
	sort.Strings(metas)
	for _, name := range metas[:len(metas)-keep] {
		base := strings.TrimSuffix(name, ".json")
		_ = os.Remove(filepath.Join(g.checkpointDir, name))
		_ = os.Remove(filepath.Join(g.checkpointDir, base+".bak"))
	}
}

func (g *Guard) ListCheckpoints(limit int) ([]Checkpoint, error) {
	if limit <= 0 {
		limit = 30
	}
	entries, err := os.ReadDir(g.checkpointDir)
	if err != nil {
		return nil, err
	}
	var metas []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			metas = append(metas, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(metas)))
	var out []Checkpoint
	for _, name := range metas {
		if len(out) >= limit {
			break
		}
		b, err := os.ReadFile(filepath.Join(g.checkpointDir, name))
		if err != nil {
			continue
		}
		var cp Checkpoint
		if json.Unmarshal(b, &cp) == nil {
			out = append(out, cp)
		}
	}
	return out, nil
}

func (g *Guard) RestoreCheckpoint(id string) (*Checkpoint, error) {
	id = filepath.Base(strings.TrimSpace(id))
	if !strings.HasPrefix(id, "cp-") {
		return nil, errors.New("invalid checkpoint id")
	}
	metaPath := filepath.Join(g.checkpointDir, id+".json")
	b, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("checkpoint not found: %s", id)
	}
	var cp Checkpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return nil, err
	}
	resolved, err := g.ResolvePath(cp.Path, true)
	if err != nil {
		return nil, err
	}
	if !cp.Existed {
		_ = os.Remove(resolved)
		return &cp, nil
	}
	bakData, err := os.ReadFile(filepath.Join(g.checkpointDir, cp.Backup))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(resolved, bakData, 0o644); err != nil {
		return nil, err
	}
	return &cp, nil
}
