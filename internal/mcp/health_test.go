package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/security"
)

func TestHealthDoesNotLeakConfiguration(t *testing.T) {
	dir := t.TempDir()
	cfgMgr, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := logger.New(dir, "ERROR", 1, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	s := NewServer(cfgMgr, log, security.NewGuard(cfgMgr))
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:28790/health", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status=%d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true {
		t.Fatalf("health ok=%v", body["ok"])
	}
	for _, key := range []string{"allowedRoots", "adminPort", "readOnlyMode", "tunnel", "defaultWorkspaceDir"} {
		if _, ok := body[key]; ok {
			t.Fatalf("health response leaked %q", key)
		}
	}
	if _, ok := body["version"]; !ok {
		t.Fatal("health response missing version")
	}
}
