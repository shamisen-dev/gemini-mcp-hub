package admin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/skills"
)

func (a *Server) handleSkills(w http.ResponseWriter, r *http.Request) {
	cfg := a.cfgMgr.Get()
	if r.Method == http.MethodGet {
		list := skills.DiscoverWithOptions(cfg.DefaultWorkspaceDir, cfg.SkillDirs, cfg.DisabledSkills, true, a.guard)
		enabledCount := 0
		for _, s := range list {
			if s.Enabled {
				enabledCount++
			}
		}
		dirs := append([]string(nil), cfg.SkillDirs...)
		if dirs == nil {
			dirs = []string{}
		}
		writeJSON(w, map[string]any{
			"ok":           true,
			"skills":       list,
			"enabledCount": enabledCount,
			"totalCount":   len(list),
			"skillDirs":    dirs,
		})
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		return
	}

	var body struct {
		Action  string `json:"action"`
		ID      string `json:"id"`
		Ref     string `json:"ref"`
		Enabled bool   `json:"enabled"`
		Path    string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	switch strings.ToLower(strings.TrimSpace(body.Action)) {
	case "read":
		wantID := strings.TrimSpace(body.ID)
		if wantID == "" {
			http.Error(w, "skill id is required", http.StatusBadRequest)
			return
		}
		list := skills.DiscoverWithOptions(cfg.DefaultWorkspaceDir, cfg.SkillDirs, cfg.DisabledSkills, true, a.guard)
		for _, sk := range list {
			if strings.EqualFold(sk.ID, wantID) {
				text, err := sk.Read(a.guard, strings.TrimSpace(body.Ref))
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				writeJSON(w, map[string]any{
					"ok":         true,
					"id":         sk.ID,
					"name":       sk.Name,
					"text":       text,
					"references": sk.References(),
				})
				return
			}
		}
		http.Error(w, "skill not found: "+wantID, http.StatusNotFound)

	case "toggle":
		id := strings.TrimSpace(body.ID)
		if id == "" {
			http.Error(w, "skill id is required", http.StatusBadRequest)
			return
		}
		if err := a.cfgMgr.Update(func(c *config.Config) {
			next := make([]string, 0, len(c.DisabledSkills)+1)
			for _, d := range c.DisabledSkills {
				if !strings.EqualFold(strings.TrimSpace(d), id) {
					next = append(next, d)
				}
			}
			if !body.Enabled {
				next = append(next, id)
			}
			c.DisabledSkills = next
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "id": id, "enabled": body.Enabled})

	case "add_dir":
		raw := strings.TrimSpace(body.Path)
		if raw == "" {
			http.Error(w, "请输入技能目录绝对路径", http.StatusBadRequest)
			return
		}
		abs, err := filepath.Abs(filepath.Clean(raw))
		if err != nil {
			http.Error(w, "无效目录路径", http.StatusBadRequest)
			return
		}
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			http.Error(w, "目录不存在或不是文件夹: "+abs, http.StatusBadRequest)
			return
		}
		if err := a.cfgMgr.Update(func(c *config.Config) {
			exists := false
			for _, d := range c.SkillDirs {
				if strings.EqualFold(filepath.Clean(d), abs) {
					exists = true
					break
				}
			}
			if !exists {
				c.SkillDirs = append(c.SkillDirs, abs)
			}
			// Ensure skill directory is readable under allowedRoots
			rootCovered := false
			lowAbs := strings.ToLower(abs)
			for _, rDir := range c.AllowedRoots {
				lr := strings.ToLower(filepath.Clean(rDir))
				if lowAbs == lr || strings.HasPrefix(lowAbs, lr+string(os.PathSeparator)) {
					rootCovered = true
					break
				}
			}
			if !rootCovered {
				c.AllowedRoots = append(c.AllowedRoots, abs)
			}
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "skillDirs": a.cfgMgr.Get().SkillDirs})

	case "remove_dir":
		raw := strings.TrimSpace(body.Path)
		clean := filepath.Clean(raw)
		if err := a.cfgMgr.Update(func(c *config.Config) {
			next := make([]string, 0, len(c.SkillDirs))
			for _, d := range c.SkillDirs {
				if !strings.EqualFold(filepath.Clean(d), clean) {
					next = append(next, d)
				}
			}
			c.SkillDirs = next
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "skillDirs": a.cfgMgr.Get().SkillDirs})

	default:
		http.Error(w, "unknown action: "+body.Action, http.StatusBadRequest)
	}
}
