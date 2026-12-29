package security

import (
	"context"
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
	auditPath     string
	mu            sync.Mutex
	cpSeq         atomic.Uint64
	auditMu       sync.Mutex
	auditRing     []AuditEvent
	cpByReq       map[string][]string
}

type Checkpoint struct {
	ID         string `json:"id"`
	Timestamp  string `json:"timestamp"`
	Path       string `json:"path"`
	Action     string `json:"action"`
	Existed    bool   `json:"existed"`
	Size       int64  `json:"size,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Backup     string `json:"backup,omitempty"`
	ReqID      string `json:"reqId,omitempty"`
	Tool       string `json:"tool,omitempty"`
	RolledBack bool   `json:"rolledBack,omitempty"`
}

// AuditEvent links a tool invocation with any file checkpoints created during that call.
type AuditEvent struct {
	ID          string         `json:"id"`
	Timestamp   string         `json:"timestamp"`
	Tool        string         `json:"tool"`
	Workspace   string         `json:"workspace,omitempty"`
	Args        map[string]any `json:"args,omitempty"`
	DurationMs  int64          `json:"durationMs"`
	IsError     bool           `json:"isError,omitempty"`
	ErrorMsg    string         `json:"errorMsg,omitempty"`
	Checkpoints []Checkpoint   `json:"checkpoints,omitempty"`
}

type auditCtxKey struct{}
type auditCtxVal struct {
	reqID string
	tool  string
}

func WithAuditContext(ctx context.Context, reqID, tool string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, auditCtxKey{}, auditCtxVal{reqID: reqID, tool: tool})
}

func AuditFromContext(ctx context.Context) (string, string) {
	if ctx == nil {
		return "", ""
	}
	if v, ok := ctx.Value(auditCtxKey{}).(auditCtxVal); ok {
		return v.reqID, v.tool
	}
	return "", ""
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
	g := &Guard{
		cfgMgr:        cfgMgr,
		checkpointDir: cpDir,
		trashDir:      trDir,
		auditPath:     filepath.Join(base, "audit-timeline.jsonl"),
		cpByReq:       make(map[string][]string),
	}
	g.loadAuditTail(200)
	return g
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
	if requireWrite && cfg.EffectiveReadOnly(resolved) {
		return "", errors.New("write blocked: project or server is in readOnlyMode")
	}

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
	return g.CreateCheckpointWithContext(context.Background(), targetPath, action)
}

func (g *Guard) CreateCheckpointWithContext(ctx context.Context, targetPath, action string) (*Checkpoint, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	reqID, toolName := AuditFromContext(ctx)
	now := time.Now()
	seq := g.cpSeq.Add(1) % 10000
	id := fmt.Sprintf("cp-%s-%03d-%04d", now.Format("20060102-150405"), now.Nanosecond()/1e6, seq)
	cp := &Checkpoint{
		ID:        id,
		Timestamp: now.Format(time.RFC3339),
		Path:      targetPath,
		Action:    action,
		ReqID:     reqID,
		Tool:      toolName,
	}

	if data, err := os.ReadFile(targetPath); err == nil {
		cp.Existed = true
		cp.Size = int64(len(data))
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

	if reqID != "" {
		g.auditMu.Lock()
		g.cpByReq[reqID] = append(g.cpByReq[reqID], id)
		g.auditMu.Unlock()
	}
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
		g.markCheckpointRolledBack(id, &cp)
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
	g.markCheckpointRolledBack(id, &cp)
	return &cp, nil
}

func (g *Guard) markCheckpointRolledBack(id string, cp *Checkpoint) {
	cp.RolledBack = true
	if metaBytes, err := json.MarshalIndent(cp, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(g.checkpointDir, id+".json"), metaBytes, 0o600)
	}
	g.auditMu.Lock()
	for i := range g.auditRing {
		for j := range g.auditRing[i].Checkpoints {
			if g.auditRing[i].Checkpoints[j].ID == id {
				g.auditRing[i].Checkpoints[j].RolledBack = true
			}
		}
	}
	g.auditMu.Unlock()
}

func (g *Guard) GetCheckpoint(id string) (*Checkpoint, error) {
	id = filepath.Base(strings.TrimSpace(id))
	if !strings.HasPrefix(id, "cp-") {
		return nil, errors.New("invalid checkpoint id")
	}
	b, err := os.ReadFile(filepath.Join(g.checkpointDir, id+".json"))
	if err != nil {
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// PreviewCheckpointDiff returns a concise human-readable before/after preview for a checkpoint.
func (g *Guard) PreviewCheckpointDiff(id string) (map[string]any, error) {
	cp, err := g.GetCheckpoint(id)
	if err != nil {
		return nil, err
	}
	var beforeTxt string
	if cp.Existed && cp.Backup != "" {
		if raw, err := os.ReadFile(filepath.Join(g.checkpointDir, cp.Backup)); err == nil {
			beforeTxt = truncatePreview(string(raw), 4000)
		}
	}
	var afterTxt string
	afterExists := false
	if resolved, err := g.ResolvePath(cp.Path, false); err == nil {
		if raw, err := os.ReadFile(resolved); err == nil {
			afterExists = true
			afterTxt = truncatePreview(string(raw), 4000)
		}
	}
	return map[string]any{
		"checkpoint":  cp,
		"before":      beforeTxt,
		"after":       afterTxt,
		"afterExists": afterExists,
	}, nil
}

func truncatePreview(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + fmt.Sprintf("\n... (%d chars truncated)", len(r)-maxRunes)
}

// RecordAuditCall appends a completed tool call and any associated file checkpoints to the audit timeline.
func (g *Guard) RecordAuditCall(reqID, toolName, workspace string, args map[string]any, durMs int64, isErr bool, errMsg string) {
	g.auditMu.Lock()
	cpIDs := g.cpByReq[reqID]
	delete(g.cpByReq, reqID)
	g.auditMu.Unlock()

	var cps []Checkpoint
	for _, cid := range cpIDs {
		if cp, err := g.GetCheckpoint(cid); err == nil && cp != nil {
			cps = append(cps, *cp)
		}
	}

	ev := AuditEvent{
		ID:          reqID,
		Timestamp:   time.Now().Format(time.RFC3339),
		Tool:        toolName,
		Workspace:   workspace,
		Args:        args,
		DurationMs:  durMs,
		IsError:     isErr,
		ErrorMsg:    errMsg,
		Checkpoints: cps,
	}

	g.auditMu.Lock()
	g.auditRing = append(g.auditRing, ev)
	if len(g.auditRing) > 250 {
		g.auditRing = append([]AuditEvent(nil), g.auditRing[len(g.auditRing)-250:]...)
	}
	if line, err := json.Marshal(ev); err == nil {
		if st, err := os.Stat(g.auditPath); err == nil && st.Size() > 2*1024*1024 {
			_ = os.Rename(g.auditPath, g.auditPath+".1")
		}
		if f, err := os.OpenFile(g.auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}
	g.auditMu.Unlock()
}

func (g *Guard) ListAuditTimeline(limit int, onlyMutations bool, toolFilter string) []AuditEvent {
	if limit <= 0 || limit > 250 {
		limit = 80
	}
	tf := strings.ToLower(strings.TrimSpace(toolFilter))
	g.auditMu.Lock()
	snap := make([]AuditEvent, len(g.auditRing))
	copy(snap, g.auditRing)
	g.auditMu.Unlock()

	out := make([]AuditEvent, 0, limit)
	for i := len(snap) - 1; i >= 0 && len(out) < limit; i-- {
		ev := snap[i]
		if onlyMutations && len(ev.Checkpoints) == 0 {
			continue
		}
		if tf != "" && !strings.Contains(strings.ToLower(ev.Tool), tf) && !strings.Contains(strings.ToLower(ev.Workspace), tf) {
			matchedCP := false
			for _, cp := range ev.Checkpoints {
				if strings.Contains(strings.ToLower(cp.Path), tf) || strings.Contains(strings.ToLower(cp.ID), tf) {
					matchedCP = true
					break
				}
			}
			if !matchedCP {
				continue
			}
		}
		// Refresh checkpoint rollback status from disk if needed
		if len(ev.Checkpoints) > 0 {
			refreshed := make([]Checkpoint, 0, len(ev.Checkpoints))
			for _, cp := range ev.Checkpoints {
				if diskCP, err := g.GetCheckpoint(cp.ID); err == nil && diskCP != nil {
					refreshed = append(refreshed, *diskCP)
				} else {
					refreshed = append(refreshed, cp)
				}
			}
			ev.Checkpoints = refreshed
		}
		out = append(out, ev)
	}
	return out
}

func (g *Guard) loadAuditTail(maxKeep int) {
	raw, err := os.ReadFile(g.auditPath)
	if err != nil {
		return
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	start := 0
	if len(lines) > maxKeep {
		start = len(lines) - maxKeep
	}
	for _, line := range lines[start:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev AuditEvent
		if json.Unmarshal([]byte(line), &ev) == nil && ev.ID != "" {
			g.auditRing = append(g.auditRing, ev)
		}
	}
}
