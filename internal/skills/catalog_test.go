package skills

import (
	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/security"
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogSourcesAndBoundaries(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	root := filepath.Join(dir, "project")
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = cfg.Update(func(c *config.Config) {
		c.DefaultWorkspaceDir = root
		c.AllowedRoots = []string{root, home}
		c.WorkspaceLock = true
	}); err != nil {
		t.Fatal(err)
	}
	put := func(base, where string) {
		p := filepath.Join(base, where)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte("# Local guide"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(root, ".")
	put(root, ".agents/skills/review")
	put(home, ".gemini/antigravity/builtin/skills/generative_ui")
	put(home, ".gemini/antigravity-cli/builtin/skills/generative_ui")
	put(home, ".gemini/antigravity/builtin/skills/native_swarm")
	put(home, ".gemini/config/plugins/example/skills/check")
	put(home, ".agents/skills/personal")
	put(home, ".unrelated/skills/hidden")
	g := security.NewGuard(cfg)
	all := discover(root, home, nil, g)
	if len(all) != 6 {
		t.Fatalf("want 6 skills, got %d", len(all))
	}
	found := Match(all, "做一个交互网页")
	if len(found) != 1 || found[0].Mode != "adapted" {
		t.Fatal("web skill match")
	}
	for _, s := range all {
		if s.ID == "antigravity:native_swarm" && s.Mode != "host" {
			t.Fatal("host only")
		}
		if _, err := s.Read(g, "../SKILL.md"); err == nil {
			t.Fatal("unexpected reference")
		}
	}
	if err = cfg.Update(func(c *config.Config) { c.AllowedRoots = []string{root} }); err != nil {
		t.Fatal(err)
	}
	if len(discover(root, home, nil, g)) != 2 {
		t.Fatal("allowed roots must be respected")
	}
	// Verify ~/.gemini/skills, built-in antigravity-local-agent, and disabledSkills
	put(home, ".gemini/skills/my-custom")
	if err = cfg.Update(func(c *config.Config) { c.AllowedRoots = []string{root, home} }); err != nil {
		t.Fatal(err)
	}
	withOpts := DiscoverWithOptions(root, nil, nil, true, g)
	hasBuiltin := false
	for _, s := range withOpts {
		if s.ID == "builtin:antigravity-local-agent" {
			hasBuiltin = true
			if text, err := s.Read(g, ""); err != nil || len(text) < 50 {
				t.Fatalf("builtin skill read failed: err=%v len=%d", err, len(text))
			}
		}
	}
	if !hasBuiltin {
		t.Fatal("expected builtin:antigravity-local-agent skill")
	}
	filtered := DiscoverWithOptions(root, nil, []string{"builtin:antigravity-local-agent"}, false, g)
	for _, s := range filtered {
		if s.ID == "builtin:antigravity-local-agent" {
			t.Fatal("disabled builtin skill should be filtered out")
		}
	}
}
