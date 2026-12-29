package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"gemini-mcp-hub/internal/config"
)

func TestConfigBundleExportImportAndModeValidation(t *testing.T) {
	tmp := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	_ = cfgMgr.Update(func(c *config.Config) {
		c.DisabledTools = []string{"desktop_input"}
	})
	projDir := filepath.Join(tmp, "demo-proj")
	_ = os.MkdirAll(projDir, 0o755)
	ps := newProjectStore(tmp)
	ps.data.Projects = []ProjectItem{{ID: "p1", Name: "Demo", Path: projDir, Color: "#60a5fa", Chats: []ProjectChat{}}}
	if raw, err := json.Marshal(ps.data); err == nil {
		_ = os.WriteFile(filepath.Join(tmp, "projects.json"), raw, 0o600)
	}
	memDir := filepath.Join(tmp, "memory")
	_ = os.MkdirAll(memDir, 0o700)
	_ = os.WriteFile(filepath.Join(memDir, "global.md"), []byte("hello"), 0o600)

	srv := &Server{cfgMgr: cfgMgr}

	// 1. Export includes disabledTools, projects, and localMemory
	req := httptest.NewRequest(http.MethodGet, "/api/config/export", nil)
	rec := httptest.NewRecorder()
	srv.handleConfigExport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("export status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var b configBundle
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("decode bundle failed: %v", err)
	}
	if len(b.Projects) != 1 || b.Projects[0].Name != "Demo" {
		t.Fatalf("expected exported project Demo, got %+v", b.Projects)
	}
	if b.LocalMemory["global"] != "hello" {
		t.Fatalf("expected exported memory global=hello, got %+v", b.LocalMemory)
	}

	// 2. Invalid mode must return 400 and NOT write memory
	badBody, _ := json.Marshal(map[string]any{
		"mode":   "foo",
		"bundle": configBundle{SchemaVersion: 1, LocalMemory: map[string]any{"evil": "nope"}},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/config/import", bytes.NewReader(badBody))
	rec = httptest.NewRecorder()
	srv.handleConfigImport(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid mode, got %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(memDir, "evil.md")); err == nil {
		t.Fatalf("invalid mode wrote evil.md to disk!")
	}

	// 3. Merge import writes projects, disabledTools, memory, AND backs up existing memory
	proj2 := filepath.Join(tmp, "proj-2")
	_ = os.MkdirAll(proj2, 0o755)
	mergeBody, _ := json.Marshal(map[string]any{
		"mode": "merge",
		"bundle": configBundle{
			SchemaVersion: 1,
			DisabledTools: []string{"browser_control"},
			Projects:      []bundleProject{{ID: "p2", Name: "Second", Path: proj2}},
			LocalMemory:   map[string]any{"global": "updated"},
		},
	})
	req = httptest.NewRequest(http.MethodPost, "/api/config/import", bytes.NewReader(mergeBody))
	rec = httptest.NewRecorder()
	srv.handleConfigImport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("merge import status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode merge response: %v", err)
	}
	bakPath, _ := resp["backupPath"].(string)
	bakRaw, err := os.ReadFile(bakPath)
	if err != nil {
		t.Fatalf("expected backup file at %s: %v", bakPath, err)
	}
	if !bytes.Contains(bakRaw, []byte(`"global": "hello"`)) {
		t.Fatalf("backup missing original memory content: %s", string(bakRaw))
	}
	psAfter := newProjectStore(tmp)
	if len(psAfter.data.Projects) != 2 {
		t.Fatalf("expected 2 projects after merge, got %d", len(psAfter.data.Projects))
	}
	if got, _ := os.ReadFile(filepath.Join(memDir, "global.md")); string(got) != "updated" {
		t.Fatalf("expected updated memory, got %q", string(got))
	}

	// 4. Restore backup reverts disabledTools, projects, memory, AND creates pre-restore snapshot
	req = httptest.NewRequest(http.MethodPost, "/api/config/restore-backup", bytes.NewReader([]byte(`{}`)))
	rec = httptest.NewRecorder()
	srv.handleConfigRestoreBackup(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore-backup status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var restResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &restResp); err != nil {
		t.Fatalf("decode restore response: %v", err)
	}
	if prePath, _ := restResp["preRestorePath"].(string); prePath == "" {
		t.Fatalf("expected preRestorePath in response")
	} else if _, err := os.Stat(prePath); err != nil {
		t.Fatalf("expected pre-restore snapshot at %s: %v", prePath, err)
	}
	if got, _ := os.ReadFile(filepath.Join(memDir, "global.md")); string(got) != "hello" {
		t.Fatalf("expected restored memory 'hello', got %q", string(got))
	}
	psRestored := newProjectStore(tmp)
	if len(psRestored.data.Projects) != 1 || psRestored.data.Projects[0].Name != "Demo" {
		t.Fatalf("expected restored 1 project Demo, got %+v", psRestored.data.Projects)
	}

	// 5. Second restore picks up the pre-restore snapshot and reverts back to the imported state
	req = httptest.NewRequest(http.MethodPost, "/api/config/restore-backup", bytes.NewReader([]byte(`{}`)))
	rec = httptest.NewRecorder()
	srv.handleConfigRestoreBackup(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second restore-backup status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(filepath.Join(memDir, "global.md")); string(got) != "updated" {
		t.Fatalf("expected second restore to revert back to 'updated', got %q", string(got))
	}
}
