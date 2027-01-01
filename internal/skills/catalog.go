// Package skills reads instruction files on demand. It does not invoke Antigravity,
// start a script, or follow arbitrary file references from Markdown.
package skills

import (
	_ "embed"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"gemini-mcp-hub/internal/security"
)

//go:embed builtin_skill_prompt.md
var builtinSkillPrompt string

type Item struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Source      string `json:"source"`
	Description string `json:"description"`
	Mode        string `json:"mode"`
	Hint        string `json:"hint,omitempty"`
	Path        string `json:"path,omitempty"`
	Enabled     bool   `json:"enabled"`
	dir         string
	builtin     bool
}

func plainDir(p string) bool {
	clean := filepath.Clean(p)
	f, err := os.Lstat(clean)
	if err != nil || !f.IsDir() || f.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return false
	}
	// Walk ancestors to reject symlinks/junctions while allowing Windows 8.3 short paths (e.g. RUNNER~1).
	for cur := clean; ; {
		fi, err := os.Lstat(cur)
		if err != nil || !fi.IsDir() || fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return false
	}
	rf, err := os.Lstat(real)
	return err == nil && rf.IsDir() && os.SameFile(f, rf)
}
func read(dir, file string, limit int) (string, error) {
	if !plainDir(dir) || !filepath.IsLocal(file) || strings.ContainsAny(file, ":\\") || !strings.EqualFold(filepath.Ext(file), ".md") {
		return "", errors.New("invalid skill document")
	}
	for _, part := range strings.Split(file, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return "", errors.New("invalid skill document")
		}
	}
	f, err := os.OpenInRoot(dir, filepath.FromSlash(file))
	if err != nil {
		return "", errors.New("skill document unavailable")
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return "", errors.New("expected regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(b) > limit || !utf8.Valid(b) {
		return "", errors.New("skill document too large or invalid UTF-8")
	}
	return strings.TrimPrefix(strings.ReplaceAll(string(b), "\r\n", "\n"), "\ufeff"), nil
}
func metadata(text, folder string) (string, string) {
	name, desc := folder, ""
	lines := strings.Split(text, "\n")
	if len(lines) > 1 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			line := lines[i]
			if strings.TrimSpace(line) == "---" {
				break
			}
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if k == "name" && v != "" && len(v) <= 120 {
				name = strings.Trim(v, "'\"")
			}
			if k == "description" {
				if strings.Trim(v, ">|+-") == "" {
					v = ""
				}
				for i+1 < len(lines) && strings.HasPrefix(lines[i+1], " ") {
					i++
					v += " " + strings.TrimSpace(lines[i])
				}
				desc = strings.Trim(strings.TrimSpace(v), "'\"")
			}
		}
	}
	if desc == "" {
		for _, line := range lines {
			if strings.HasPrefix(line, "# ") {
				desc = strings.TrimSpace(line[2:])
				break
			}
		}
	}
	if utf8.RuneCountInString(desc) > 360 {
		desc = string([]rune(desc)[:360]) + "…"
	}
	return name, desc
}
func adapter(source, folder string) (string, string) {
	if source != "antigravity" {
		return "guide", ""
	}
	switch folder {
	case "generative_ui":
		return "adapted", "用 write_file 生成本地 HTML，preview_media 获取预览，browser_control 检查交互与布局。"
	case "document_deliverables":
		return "adapted", "用 run_script 调用本机可用的文档库，重新打开产物检查结构，无法渲染时明确说明。"
	case "memory":
		return "adapted", "仅使用 Hub 的 local_memory，不能读取 Antigravity 会话记忆。"
	case "agy-customizations", "antigravity_guide", "mcp-app-development":
		return "guide", ""
	default:
		return "host", "涉及 Antigravity 专属环境，仅供查看，Hub 不会启动原生代理或后台服务。"
	}
}

func Discover(root string, g *security.Guard) []Item {
	home, _ := os.UserHomeDir()
	return discover(root, home, nil, g)
}

// DiscoverWithOptions scans project, personal (~/.gemini/skills, ~/.agents/skills, etc.),
// Antigravity, plugin, and user-configured custom skill directories, prepending the
// built-in antigravity-local-agent skill guide and applying disabledSkills filters.
func DiscoverWithOptions(root string, extraDirs, disabled []string, includeDisabled bool, g *security.Guard) []Item {
	home, _ := os.UserHomeDir()
	dis := make(map[string]bool, len(disabled))
	for _, id := range disabled {
		id = strings.ToLower(strings.TrimSpace(id))
		if id != "" {
			dis[id] = true
		}
	}
	var out []Item
	if strings.TrimSpace(builtinSkillPrompt) != "" {
		bID := "builtin:antigravity-local-agent"
		en := !dis[bID]
		if includeDisabled || en {
			out = append(out, Item{
				ID:          bID,
				Name:        "antigravity-local-agent",
				Source:      "builtin",
				Description: "Gemini MCP Hub 官方内置系统技能模板（docs/SKILL-PROMPT.md），可直接读取或一键复制到 Gemini 网页端「Skill」。",
				Mode:        "guide",
				Path:        "docs/SKILL-PROMPT.md",
				Enabled:     en,
				builtin:     true,
			})
		}
	}
	for _, it := range discover(root, home, extraDirs, g) {
		en := !dis[strings.ToLower(it.ID)]
		it.Enabled = en
		if includeDisabled || en {
			out = append(out, it)
		}
	}
	return out
}

func discover(root, home string, extraDirs []string, g *security.Guard) []Item {
	out := []Item{}
	seen := map[string]bool{}
	add := func(dir, src, folder string) {
		id := src + ":" + folder
		if seen[id] || len(out) >= 384 || strings.ContainsAny(folder, "\r\n:") || strings.HasPrefix(folder, ".") {
			return
		}
		if _, err := g.ResolvePath(filepath.Join(dir, "SKILL.md"), false); err != nil {
			return
		}
		data, err := read(dir, "SKILL.md", 512<<10)
		if err != nil || strings.TrimSpace(data) == "" {
			return
		}
		name, d := metadata(data, folder)
		mode, hint := adapter(src, folder)
		out = append(out, Item{ID: id, Name: g.RedactOutput(name), Source: src, Description: g.RedactOutput(d), Mode: mode, Hint: hint, Path: filepath.Join(dir, "SKILL.md"), Enabled: true, dir: dir})
		seen[id] = true
	}
	scan := func(base, src string) {
		if !plainDir(base) {
			return
		}
		dirs, _ := os.ReadDir(base)
		for _, d := range dirs {
			if d.IsDir() {
				add(filepath.Join(base, d.Name()), src, d.Name())
			}
		}
	}
	if filepath.IsAbs(root) && plainDir(root) {
		add(root, "project", "root")
		for _, sub := range []string{".agents/skills", ".agent/skills", ".gemini/skills", "skills"} {
			scan(filepath.Join(root, sub), "project")
		}
	}
	if filepath.IsAbs(home) {
		for _, sub := range []string{".gemini/skills", ".gemini/config/skills", ".gemini/antigravity/skills", ".agents/skills"} {
			scan(filepath.Join(home, sub), "personal")
		}
		for _, sub := range []string{".gemini/antigravity/builtin/skills", ".gemini/antigravity-cli/builtin/skills"} {
			scan(filepath.Join(home, sub), "antigravity")
		}
		plugins := filepath.Join(home, ".gemini/config/plugins")
		if plainDir(plugins) {
			dirs, _ := os.ReadDir(plugins)
			for _, d := range dirs {
				if d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
					scan(filepath.Join(plugins, d.Name(), "skills"), "plugin/"+d.Name())
				}
			}
		}
	}
	for _, rawDir := range extraDirs {
		d := strings.TrimSpace(rawDir)
		if d == "" {
			continue
		}
		if abs, err := filepath.Abs(filepath.Clean(d)); err == nil && plainDir(abs) {
			add(abs, "custom", filepath.Base(abs))
			scan(abs, "custom")
		}
	}
	return out
}

func (s Item) References() []string {
	if s.builtin {
		return nil
	}
	var list []string
	for _, sub := range []string{"references", "docs"} {
		base := filepath.Join(s.dir, sub)
		if !plainDir(base) {
			continue
		}
		entries, _ := os.ReadDir(base)
		for _, e := range entries {
			if len(list) >= 60 {
				return list
			}
			if e.Type().IsRegular() && !strings.HasPrefix(e.Name(), ".") && strings.EqualFold(filepath.Ext(e.Name()), ".md") {
				list = append(list, sub+"/"+e.Name())
			}
		}
	}
	return list
}
func (s Item) Read(g *security.Guard, file string) (string, error) {
	if s.builtin {
		if file != "" && file != "SKILL.md" {
			return "", errors.New("unknown skill reference")
		}
		text := strings.TrimPrefix(strings.ReplaceAll(builtinSkillPrompt, "\r\n", "\n"), "\ufeff")
		return g.RedactOutput(text), nil
	}
	if file == "" {
		file = "SKILL.md"
	}
	if file != "SKILL.md" {
		ok := false
		for _, ref := range s.References() {
			if ref == file {
				ok = true
				break
			}
		}
		if !ok {
			return "", errors.New("unknown skill reference")
		}
	}
	if _, err := g.ResolvePath(filepath.Join(s.dir, file), false); err != nil {
		return "", errors.New("skill path blocked")
	}
	data, err := read(s.dir, file, 512<<10)
	if err != nil {
		return "", err
	}
	return g.RedactOutput(data), nil
}
func Match(items []Item, q string) []Item {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return items
	}
	scores := map[string]int{}
	var result []Item
	for _, s := range items {
		keys := strings.ToLower(s.Name + " " + s.ID)
		body := strings.ToLower(s.Description)
		score := 0
		if strings.Contains(q, strings.ToLower(s.Name)) || strings.Contains(q, strings.ToLower(s.ID)) {
			score += 100
		}
		for _, word := range strings.FieldsFunc(q, func(r rune) bool { return strings.ContainsRune(" ，。、：.\n,;:/", r) }) {
			if len(word) < 2 {
				continue
			}
			if strings.Contains(keys, word) {
				score += 8
			} else if strings.Contains(body, word) {
				score += 2
			}
		}
		if s.Source == "antigravity" {
			aliases := map[string][]string{"generative_ui": {"网页", "页面", "图表", "交互", "可视化", "前端", "html", "dashboard"}, "document_deliverables": {"表格", "文档", "幻灯片", "演示文稿", "pdf", "excel", "word", "ppt"}, "memory": {"记忆", "偏好"}, "mcp-app-development": {"mcp 应用", "mcp app"}, "agy-customizations": {"自定义技能", "创建技能"}}
			for _, term := range aliases[s.Name] {
				if strings.Contains(q, term) {
					score += 12
				}
			}
		}
		if score > 0 {
			if s.Source == "project" {
				score += 6
			}
			scores[s.ID] = score
			result = append(result, s)
		}
	}
	sort.SliceStable(result, func(i, j int) bool { return scores[result[i].ID] > scores[result[j].ID] })
	return result
}
