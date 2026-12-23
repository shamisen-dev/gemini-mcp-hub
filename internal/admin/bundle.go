package admin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gemini-mcp-hub/internal/config"
)

// configBundle is a secret-free export/import snapshot of non-sensitive user preferences.
// Sensitive fields (secretPath, tunnel tokens, vision API keys, custom tool secrets/env) are NEVER exported.
type configBundle struct {
	SchemaVersion int             `json:"schemaVersion"`
	ExportedAt    string          `json:"exportedAt"`
	DisabledTools []string        `json:"disabledTools,omitempty"`
	Projects      []bundleProject `json:"projects,omitempty"`
	LocalMemory   map[string]any  `json:"localMemory,omitempty"`
}

type bundleProject struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Color  string `json:"color,omitempty"`
	Exists bool   `json:"exists"`
}

func (a *Server) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	includeMemory := r.URL.Query().Get("includeMemory") != "0"
	cfg := a.cfgMgr.Get()
	dataDir := a.cfgMgr.DataDir()

	bundle := configBundle{
		SchemaVersion: 1,
		ExportedAt:    time.Now().Format(time.RFC3339),
		DisabledTools: append([]string(nil), cfg.DisabledTools...),
		LocalMemory:   map[string]any{},
	}

	// Export projects (metadata only, without chat history)
	if ps := newProjectStore(dataDir); ps != nil {
		for _, p := range ps.data.Projects {
			_, err := os.Stat(p.Path)
			bundle.Projects = append(bundle.Projects, bundleProject{
				ID:     p.ID,
				Name:   p.Name,
				Path:   p.Path,
				Color:  p.Color,
				Exists: err == nil,
			})
		}
	}

	// Export local memory markdown files if requested
	if includeMemory {
		memDir := filepath.Join(dataDir, "memory")
		if entries, err := os.ReadDir(memDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
					continue
				}
				if b, err := os.ReadFile(filepath.Join(memDir, e.Name())); err == nil {
					key := strings.TrimSuffix(e.Name(), ".md")
					bundle.LocalMemory[key] = string(b)
				}
			}
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="gemini-mcp-hub-bundle.json"`)
	_ = json.NewEncoder(w).Encode(bundle)
}

func (a *Server) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Mode   string       `json:"mode"`   // "preview" (default), "merge", "replace"
		Bundle configBundle `json:"bundle"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON bundle: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Bundle.SchemaVersion != 1 {
		http.Error(w, "unsupported schemaVersion (expected 1)", http.StatusBadRequest)
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "preview"
	}
	if mode != "preview" && mode != "merge" && mode != "replace" {
		http.Error(w, "invalid mode (expected preview, merge, or replace)", http.StatusBadRequest)
		return
	}

	var warnings []string
	for i := range req.Bundle.Projects {
		p := strings.TrimSpace(req.Bundle.Projects[i].Path)
		if p != "" {
			if _, err := os.Stat(p); err != nil {
				req.Bundle.Projects[i].Exists = false
				warnings = append(warnings, "project path does not exist on this machine: "+p)
			} else {
				req.Bundle.Projects[i].Exists = true
			}
		}
	}

	if mode == "preview" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":            true,
			"mode":          "preview",
			"disabledTools": len(req.Bundle.DisabledTools),
			"projects":      req.Bundle.Projects,
			"memoryKeys":    len(req.Bundle.LocalMemory),
			"warnings":      warnings,
		})
		return
	}

	dataDir := a.cfgMgr.DataDir()
	// Auto-backup existing settings (disabledTools + projects.json + memory/*.md) before modifying disk
	backupDir := filepath.Join(dataDir, "backups")
	_ = os.MkdirAll(backupDir, 0o700)
	backupPath := filepath.Join(backupDir, fmt.Sprintf("pre-import-%s.json", time.Now().Format("20060102-150405")))
	{
		curCfg := a.cfgMgr.Get()
		snap := map[string]any{
			"timestamp":     time.Now().Format(time.RFC3339),
			"disabledTools": curCfg.DisabledTools,
		}
		if rawProj, err := os.ReadFile(filepath.Join(dataDir, "projects.json")); err == nil {
			var projObj any
			if json.Unmarshal(rawProj, &projObj) == nil {
				snap["projects"] = projObj
			}
		}
		memBackup := map[string]string{}
		memDir := filepath.Join(dataDir, "memory")
		if entries, err := os.ReadDir(memDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
					continue
				}
				if b, err := os.ReadFile(filepath.Join(memDir, e.Name())); err == nil {
					memBackup[strings.TrimSuffix(e.Name(), ".md")] = string(b)
				}
			}
		}
		if len(memBackup) > 0 {
			snap["localMemory"] = memBackup
		}
		if b, err := json.MarshalIndent(snap, "", "  "); err == nil {
			if err := os.WriteFile(backupPath, b, 0o600); err != nil {
				http.Error(w, "failed to write pre-import backup: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}

	// Update disabledTools (preserve existing secrets on disk)
	if err := a.cfgMgr.Update(func(c *config.Config) {
		if mode == "replace" {
			c.DisabledTools = append([]string(nil), req.Bundle.DisabledTools...)
		} else if len(req.Bundle.DisabledTools) > 0 {
			seen := map[string]bool{}
			for _, t := range c.DisabledTools {
				seen[t] = true
			}
			for _, t := range req.Bundle.DisabledTools {
				if t != "" && !seen[t] {
					seen[t] = true
					c.DisabledTools = append(c.DisabledTools, t)
				}
			}
		}
	}); err != nil {
		http.Error(w, "failed to update config: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Update projects.json
	if len(req.Bundle.Projects) > 0 || mode == "replace" {
		ps := newProjectStore(dataDir)
		now := time.Now().Format(time.RFC3339)
		if mode == "replace" {
			ps.data.Projects = []ProjectItem{}
		}
		existingByPath := map[string]bool{}
		for _, ex := range ps.data.Projects {
			existingByPath[strings.ToLower(strings.TrimSpace(ex.Path))] = true
		}
		for i, bp := range req.Bundle.Projects {
			name := strings.TrimSpace(bp.Name)
			path := strings.TrimSpace(bp.Path)
			if name == "" && path == "" {
				continue
			}
			if mode == "merge" && path != "" && existingByPath[strings.ToLower(path)] {
				continue
			}
			id := strings.TrimSpace(bp.ID)
			if id == "" {
				id = fmt.Sprintf("proj-imp-%d-%d", time.Now().UnixNano(), i)
			}
			color := strings.TrimSpace(bp.Color)
			if color == "" {
				color = defaultProjectColors[i%len(defaultProjectColors)]
			}
			ps.data.Projects = append(ps.data.Projects, ProjectItem{
				ID:        id,
				Name:      name,
				Path:      path,
				Color:     color,
				Chats:     []ProjectChat{},
				CreatedAt: now,
				UpdatedAt: now,
			})
			if path != "" {
				existingByPath[strings.ToLower(path)] = true
			}
		}
		if raw, err := json.MarshalIndent(ps.data, "", "  "); err == nil {
			if err := os.WriteFile(filepath.Join(dataDir, "projects.json"), raw, 0o600); err != nil {
				http.Error(w, "failed to write projects.json: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}

	// Update local memory markdown files
	if len(req.Bundle.LocalMemory) > 0 {
		memDir := filepath.Join(dataDir, "memory")
		if err := os.MkdirAll(memDir, 0o700); err != nil {
			http.Error(w, "failed to create memory dir: "+err.Error(), http.StatusInternalServerError)
			return
		}
		for k, v := range req.Bundle.LocalMemory {
			safeKey := filepath.Base(strings.TrimSpace(k))
			if safeKey == "" || safeKey == "." || safeKey == ".." {
				continue
			}
			if txt, ok := v.(string); ok {
				if err := os.WriteFile(filepath.Join(memDir, safeKey+".md"), []byte(txt), 0o600); err != nil {
					http.Error(w, "failed to write memory file: "+err.Error(), http.StatusInternalServerError)
					return
				}
			}
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":         true,
		"mode":       mode,
		"applied":    true,
		"backupPath": backupPath,
		"warnings":   warnings,
	})
}

func (a *Server) handleConfigRestoreBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	dataDir := a.cfgMgr.DataDir()
	backupDir := filepath.Join(dataDir, "backups")
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		http.Error(w, "没有找到可恢复的备份文件", http.StatusNotFound)
		return
	}
	var latest string
	var latestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if !strings.HasPrefix(e.Name(), "pre-import-") && !strings.HasPrefix(e.Name(), "pre-restore-") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if latest == "" || fi.ModTime().After(latestMod) || (fi.ModTime().Equal(latestMod) && e.Name() > latest) {
			latest = e.Name()
			latestMod = fi.ModTime()
		}
	}
	if latest == "" {
		http.Error(w, "没有找到可恢复的备份文件", http.StatusNotFound)
		return
	}
	raw, err := os.ReadFile(filepath.Join(backupDir, latest))
	if err != nil {
		http.Error(w, "failed to read backup: "+err.Error(), http.StatusInternalServerError)
		return
	}
	var snap struct {
		DisabledTools []string          `json:"disabledTools"`
		Projects      json.RawMessage   `json:"projects"`
		LocalMemory   map[string]string `json:"localMemory"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		http.Error(w, "invalid backup file: "+err.Error(), http.StatusInternalServerError)
		return
	}
	// Save a pre-restore snapshot of current state so accidental restores can be undone
	preRestorePath := filepath.Join(backupDir, fmt.Sprintf("pre-restore-%s.json", time.Now().Format("20060102-150405")))
	{
		curCfg := a.cfgMgr.Get()
		curSnap := map[string]any{
			"timestamp":     time.Now().Format(time.RFC3339),
			"disabledTools": curCfg.DisabledTools,
		}
		if rawProj, err := os.ReadFile(filepath.Join(dataDir, "projects.json")); err == nil {
			var projObj any
			if json.Unmarshal(rawProj, &projObj) == nil {
				curSnap["projects"] = projObj
			}
		}
		memCur := map[string]string{}
		if entries, err := os.ReadDir(filepath.Join(dataDir, "memory")); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
					continue
				}
				if b, err := os.ReadFile(filepath.Join(dataDir, "memory", e.Name())); err == nil {
					memCur[strings.TrimSuffix(e.Name(), ".md")] = string(b)
				}
			}
		}
		if len(memCur) > 0 {
			curSnap["localMemory"] = memCur
		}
		if b, err := json.MarshalIndent(curSnap, "", "  "); err == nil {
			if err := os.WriteFile(preRestorePath, b, 0o600); err != nil {
				http.Error(w, "failed to write pre-restore snapshot: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	if err := a.cfgMgr.Update(func(c *config.Config) {
		c.DisabledTools = append([]string(nil), snap.DisabledTools...)
	}); err != nil {
		http.Error(w, "failed to restore disabledTools: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if len(snap.Projects) > 0 && string(snap.Projects) != "null" {
		if err := os.WriteFile(filepath.Join(dataDir, "projects.json"), snap.Projects, 0o600); err != nil {
			http.Error(w, "failed to restore projects.json: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if len(snap.LocalMemory) > 0 {
		memDir := filepath.Join(dataDir, "memory")
		if err := os.MkdirAll(memDir, 0o700); err != nil {
			http.Error(w, "failed to create memory dir: "+err.Error(), http.StatusInternalServerError)
			return
		}
		for k, v := range snap.LocalMemory {
			safeKey := filepath.Base(strings.TrimSpace(k))
			if safeKey == "" || safeKey == "." || safeKey == ".." {
				continue
			}
			if err := os.WriteFile(filepath.Join(memDir, safeKey+".md"), []byte(v), 0o600); err != nil {
				http.Error(w, "failed to restore memory file: "+err.Error(), http.StatusInternalServerError)
				return
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":             true,
		"restored":       latest,
		"preRestorePath": preRestorePath,
	})
}
