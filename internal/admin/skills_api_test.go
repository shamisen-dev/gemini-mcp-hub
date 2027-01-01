package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/security"
)

func TestSkillsAPIListReadToggleAndCustomDir(t *testing.T) {
	dir := t.TempDir()
	customRoot := filepath.Join(dir, "my-skills")
	customSkill := filepath.Join(customRoot, "hello-skill")
	if err := os.MkdirAll(customSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customSkill, "SKILL.md"), []byte("---\nname: hello-skill\ndescription: Custom test skill\n---\n# Hello\nBody text."), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := logger.New(dir, "ERROR", 1, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	guard := security.NewGuard(cfgMgr)
	mcpSrv := mcp.NewServer(cfgMgr, log, guard)
	defer mcpSrv.Close()
	srv := New(cfgMgr, log, guard, mcpSrv, nil, nil, nil)
	h := srv.Handler()

	// 1. GET /api/skills returns built-in antigravity-local-agent skill
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:28791/api/skills", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "builtin:antigravity-local-agent") {
		t.Fatalf("expected builtin skill in GET /api/skills, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. POST add_dir registers custom skill folder and discovers hello-skill
	addBody, _ := json.Marshal(map[string]any{"action": "add_dir", "path": customRoot})
	reqAdd := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:28791/api/skills", strings.NewReader(string(addBody)))
	reqAdd.Header.Set("Origin", "http://127.0.0.1:28791")
	recAdd := httptest.NewRecorder()
	h.ServeHTTP(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("add_dir failed: %d %s", recAdd.Code, recAdd.Body.String())
	}

	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:28791/api/skills", nil))
	if !strings.Contains(rec2.Body.String(), "custom:hello-skill") {
		t.Fatalf("expected custom:hello-skill after add_dir, got %s", rec2.Body.String())
	}

	// 3. POST read returns SKILL.md content
	readReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:28791/api/skills", strings.NewReader(`{"action":"read","id":"custom:hello-skill"}`))
	readReq.Header.Set("Origin", "http://127.0.0.1:28791")
	recRead := httptest.NewRecorder()
	h.ServeHTTP(recRead, readReq)
	if recRead.Code != http.StatusOK || !strings.Contains(recRead.Body.String(), "Body text.") {
		t.Fatalf("read skill failed: %d %s", recRead.Code, recRead.Body.String())
	}

	// 4. POST toggle disables skill
	togReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:28791/api/skills", strings.NewReader(`{"action":"toggle","id":"custom:hello-skill","enabled":false}`))
	togReq.Header.Set("Origin", "http://127.0.0.1:28791")
	recTog := httptest.NewRecorder()
	h.ServeHTTP(recTog, togReq)
	if recTog.Code != http.StatusOK {
		t.Fatalf("toggle skill failed: %d %s", recTog.Code, recTog.Body.String())
	}
	if len(cfgMgr.Get().DisabledSkills) != 1 || cfgMgr.Get().DisabledSkills[0] != "custom:hello-skill" {
		t.Fatalf("unexpected disabledSkills: %v", cfgMgr.Get().DisabledSkills)
	}
}
