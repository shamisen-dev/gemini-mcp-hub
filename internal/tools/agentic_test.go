package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/security"
)

func TestReadProjectRulesUTF8AndNotice(t *testing.T) {
	tmp := t.TempDir()
	// Write >4KB of multi-byte UTF-8 Chinese characters
	content := strings.Repeat("约定内容", 400) // ~4800 bytes
	if err := os.WriteFile(filepath.Join(tmp, ".hubrules"), []byte(content), 0o600); err != nil {
		t.Fatalf("write .hubrules: %v", err)
	}
	res := readProjectRules(tmp, 4096)
	if res == nil {
		t.Fatalf("expected projectRules, got nil")
	}
	if res["file"] != ".hubrules" {
		t.Fatalf("expected file=.hubrules, got %v", res["file"])
	}
	if res["truncated"] != true {
		t.Fatalf("expected truncated=true")
	}
	body, _ := res["content"].(string)
	if !utf8.ValidString(body) {
		t.Fatalf("truncated UTF-8 body is invalid")
	}
}

func TestUndoLastEditRestoreAndEmpty(t *testing.T) {
	tmp := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	log, err := logger.New(tmp, "info", 100, 1024*1024, false)
	if err != nil {
		t.Fatalf("logger.New: %v", err)
	}
	defer log.Close()
	guard := security.NewGuard(cfgMgr)
	b := NewBundle(cfgMgr, log, guard)

	// Empty state returns friendly error
	if _, err := b.handleUndoLastEdit(context.Background(), map[string]any{}); err == nil {
		t.Fatalf("expected error when no checkpoints exist")
	}

	wsDir := filepath.Join(tmp, "workspace")
	_ = os.MkdirAll(wsDir, 0o755)
	target := filepath.Join(wsDir, "note.txt")
	if err := os.WriteFile(target, []byte("v1"), 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if _, err := guard.CreateCheckpoint(target, "edit_file"); err != nil {
		t.Fatalf("CreateCheckpoint: %v", err)
	}
	if err := os.WriteFile(target, []byte("v2"), 0o600); err != nil {
		t.Fatalf("write v2: %v", err)
	}

	// preview_only does not revert file
	if _, err := b.handleUndoLastEdit(context.Background(), map[string]any{"preview_only": true}); err != nil {
		t.Fatalf("preview_only failed: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "v2" {
		t.Fatalf("preview_only modified file: got %q", string(got))
	}

	// actual undo restores v1
	if _, err := b.handleUndoLastEdit(context.Background(), map[string]any{}); err != nil {
		t.Fatalf("undo_last_edit failed: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "v1" {
		t.Fatalf("expected restored v1, got %q", string(got))
	}
}
