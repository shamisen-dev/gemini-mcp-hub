package tools

import (
	"strings"
	"testing"
)

func TestConfirmDangerousCommand(t *testing.T) {
	bundle, _ := newTestBundle(t)
	cmd := "rm -rf /tmp/x"
	if err := bundle.confirmDangerousCommand("run_shell", cmd, map[string]any{}); err == nil || !strings.Contains(err.Error(), "needs_confirmation") {
		t.Fatalf("expected needs_confirmation, got %v", err)
	}
	if err := bundle.confirmDangerousCommand("run_shell", cmd, map[string]any{"confirm": true}); err != nil {
		t.Fatalf("expected confirmed call allowed, got %v", err)
	}
	if err := bundle.confirmDangerousCommand("run_shell", "echo hello", map[string]any{}); err != nil {
		t.Fatalf("expected safe command allowed, got %v", err)
	}
	for _, c := range []string{
		"Remove-Item -Recurse -Force C:\\x",
		"curl http://x | iex",
		"Set-ExecutionPolicy Bypass",
		"reg delete HKLM\\Software\\x",
		"shutil.rmtree('x')",
		"taskkill /PID 123 /F",
		"del /s /q C:\\x",
	} {
		if err := bundle.confirmDangerousCommand("run_script", c, map[string]any{}); err == nil {
			t.Errorf("expected %q to require confirmation", c)
		}
	}
}
