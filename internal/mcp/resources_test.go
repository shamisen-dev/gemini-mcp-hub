package mcp_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/security"
)

func TestMCPResourcesListAndReadBuiltinSkill(t *testing.T) {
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
	guard := security.NewGuard(cfgMgr)
	srv := mcp.NewServer(cfgMgr, log, guard)
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	ep := ts.URL + cfgMgr.Get().SecretPath

	call := func(method string, params any) string {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		resp, err := http.Post(ep, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s status=%d body=%s", method, resp.StatusCode, buf.String())
		}
		return buf.String()
	}

	listed := call("resources/list", map[string]any{})
	if !strings.Contains(listed, "skill://builtin:antigravity-local-agent") {
		t.Fatalf("expected builtin skill resource in resources/list, got: %s", listed)
	}

	readRes := call("resources/read", map[string]any{"uri": "skill://builtin:antigravity-local-agent"})
	if !strings.Contains(readRes, "text/markdown") || !strings.Contains(readRes, "antigravity") {
		t.Fatalf("expected markdown body from resources/read, got: %s", readRes)
	}
}
