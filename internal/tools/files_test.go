package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/security"
)

func newTestBundle(t *testing.T) (*Bundle, string) {
	t.Helper()
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := logger.New(dir, "INFO", 5, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	bundle := NewBundle(cfgMgr, log, security.NewGuard(cfgMgr))
	t.Cleanup(func() { bundle.Shutdown() })
	return bundle, cfgMgr.Get().DefaultWorkspaceDir
}

func TestEditFileReplaceAll(t *testing.T) {
	bundle, workspace := newTestBundle(t)
	path := filepath.Join(workspace, "chapter.txt")
	if err := os.WriteFile(path, []byte("张三笑了。张三走了。\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := bundle.handleEditFile(context.Background(), map[string]any{
		"path":        path,
		"target":      "张三",
		"replacement": "李四",
	}); err == nil {
		t.Fatalf("expected ambiguous target error without replace_all")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "张三笑了。张三走了。\n" {
		t.Fatalf("file changed after rejected edit: %q", got)
	}

	if _, err := bundle.handleEditFile(context.Background(), map[string]any{
		"path":        path,
		"target":      "张三",
		"replacement": "李四",
		"replace_all": true,
	}); err != nil {
		t.Fatalf("replace_all edit failed: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := "李四笑了。李四走了。\n"; string(got) != want {
		t.Fatalf("content=%q want %q", got, want)
	}
	if strings.Count(string(got), "李四") != 2 {
		t.Fatalf("expected 2 replacements, got %d", strings.Count(string(got), "李四"))
	}
}
