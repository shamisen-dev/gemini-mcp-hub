package mcp_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"gemini-mcp-hub/internal/config"
	"gemini-mcp-hub/internal/logger"
	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
	"gemini-mcp-hub/internal/sandbox"
	"gemini-mcp-hub/internal/security"
	"gemini-mcp-hub/internal/tools"
)

func TestMCPCoreWorkflowAndSecurity(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.json")
	cfgMgr, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := cfgMgr.Update(func(c *config.Config) {
		c.AllowedRoots = []string{tmp}
		c.DefaultWorkspaceDir = tmp
		c.LogDir = filepath.Join(tmp, "logs")
	}); err != nil {
		t.Fatalf("cfgMgr.Update: %v", err)
	}

	log, err := logger.New(filepath.Join(tmp, "logs"), "debug", 2, 2, false)
	if err != nil {
		t.Fatalf("logger.New: %v", err)
	}
	defer log.Close()

	guard := security.NewGuard(cfgMgr)
	mediaStore := media.NewStore(cfgMgr, log, guard)
	sbMgr := sandbox.New(log)
	defer sbMgr.Close()
	srv := mcp.NewServer(cfgMgr, log, guard)
	defer srv.Close()
	srv.SetMediaHandler(mediaStore)
	bundle := tools.NewBundle(cfgMgr, log, guard)
	bundle.SetMediaStore(mediaStore)
	bundle.SetSandboxManager(sbMgr)
	bundle.RegisterAll(srv)
	defer bundle.Shutdown()

	if srv.ToolCount() != 35 {
		t.Fatalf("expected 35 tools, got %d", srv.ToolCount())
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	endpoint := ts.URL + cfgMgr.Get().SecretPath

	callRPC := func(method string, params any) map[string]any {
		t.Helper()
		payload := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
		b, _ := json.Marshal(payload)
		resp, err := http.Post(endpoint, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatalf("POST %s: %v", method, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s status=%d", method, resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		return out
	}

	// 1. initialize
	initRes := callRPC("initialize", map[string]any{})
	if initRes["result"] == nil {
		t.Fatalf("initialize failed: %+v", initRes)
	}

	// 2. tools/list
	listRes := callRPC("tools/list", map[string]any{})
	toolsArr := listRes["result"].(map[string]any)["tools"].([]any)
	if len(toolsArr) != 35 {
		t.Fatalf("tools/list returned %d tools", len(toolsArr))
	}

	// Verify .ps1 auto UTF-8 BOM
	psFile := filepath.Join(tmp, "cn_test.ps1")
	_ = callRPC("tools/call", map[string]any{
		"name":      "write_file",
		"arguments": map[string]any{"path": psFile, "content": "Write-Output '你好中文'"},
	})
	psRaw, _ := os.ReadFile(psFile)
	if len(psRaw) < 3 || psRaw[0] != 0xEF || psRaw[1] != 0xBB || psRaw[2] != 0xBF {
		t.Fatalf("expected UTF-8 BOM on .ps1 file, got %x", psRaw[:min(3, len(psRaw))])
	}

	// 2a. run_pipeline + project_bootstrap + local_memory
	pipeRes := callRPC("tools/call", map[string]any{
		"name": "run_pipeline",
		"arguments": map[string]any{
			"steps": []map[string]any{
				{"tool": "local_memory", "arguments": map[string]any{"action": "append", "topic": "global", "content": "Always run go test"}},
				{"tool": "project_bootstrap", "arguments": map[string]any{"path": tmp}},
			},
		},
	})
	pipeTxt := pipeRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(pipeTxt, "Always run go test") {
		t.Fatalf("run_pipeline + memory + bootstrap failed: %s", pipeTxt)
	}

	// 2b. batch_read + code_outline
	goSample := filepath.Join(tmp, "sample.go")
	_ = os.WriteFile(goSample, []byte("package demo\n\ntype Engine struct{}\n\nfunc RunEngine() {}\n"), 0o644)
	olRes := callRPC("tools/call", map[string]any{
		"name":      "code_outline",
		"arguments": map[string]any{"path": goSample},
	})
	olText := olRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(olText, "RunEngine") || !strings.Contains(olText, "Engine") {
		t.Fatalf("code_outline missed symbols: %s", olText)
	}
	brRes := callRPC("tools/call", map[string]any{
		"name": "batch_read",
		"arguments": map[string]any{
			"files": []map[string]any{{"path": goSample}},
		},
	})
	brText := brRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(brText, "RunEngine") {
		t.Fatalf("batch_read failed: %s", brText)
	}

	// 3. write_file -> edit_file -> grep_search -> checkpoint restore
	sampleFile := filepath.Join(tmp, "hello.txt")
	wRes := callRPC("tools/call", map[string]any{
		"name":      "write_file",
		"arguments": map[string]any{"path": sampleFile, "content": "alpha\nbeta\ngamma\n"},
	})
	if wRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("write_file error: %+v", wRes)
	}

	eRes := callRPC("tools/call", map[string]any{
		"name":      "edit_file",
		"arguments": map[string]any{"path": sampleFile, "target": "beta", "replacement": "BETA_UPDATED"},
	})
	editText := eRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var editParsed map[string]any
	_ = json.Unmarshal([]byte(editText), &editParsed)
	cpID, _ := editParsed["checkpoint_id"].(string)
	if cpID == "" {
		t.Fatalf("expected checkpoint_id from edit_file, got %s", editText)
	}

	gRes := callRPC("tools/call", map[string]any{
		"name":      "grep_search",
		"arguments": map[string]any{"query": "BETA_UPDATED", "path": tmp},
	})
	gText := gRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(gText, "BETA_UPDATED") {
		t.Fatalf("grep_search missed updated text: %s", gText)
	}

	// Restore checkpoint
	rRes := callRPC("tools/call", map[string]any{
		"name":      "fs_manage",
		"arguments": map[string]any{"action": "restore_checkpoint", "checkpoint_id": cpID},
	})
	if rRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("restore_checkpoint failed: %+v", rRes)
	}
	restoredBytes, _ := os.ReadFile(sampleFile)
	if !strings.Contains(string(restoredBytes), "beta") || strings.Contains(string(restoredBytes), "BETA_UPDATED") {
		t.Fatalf("checkpoint did not restore original content: %q", string(restoredBytes))
	}

	// 4. Security: block reading config.json itself
	secRes := callRPC("tools/call", map[string]any{
		"name":      "read_file",
		"arguments": map[string]any{"path": cfgPath},
	})
	if secRes["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected security block when reading config.json: %+v", secRes)
	}

	// 4b. Local image visual inspection & 1-click preview via preview_media + read_file
	pngPath := filepath.Join(tmp, "sample.png")
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 120; x++ {
			img.SetRGBA(x, y, color.RGBA{90, 140, 240, 255})
		}
	}
	if pf, err := os.Create(pngPath); err == nil {
		_ = png.Encode(pf, img)
		pf.Close()
	}
	pmRes := callRPC("tools/call", map[string]any{
		"name":      "preview_media",
		"arguments": map[string]any{"path": pngPath, "title": "Unit Test Banner"},
	})
	pmContent := pmRes["result"].(map[string]any)["content"].([]any)
	if len(pmContent) < 2 || pmContent[1].(map[string]any)["type"] != "image" {
		t.Fatalf("expected preview_media to return text + inline image block, got %+v", pmContent)
	}
	var pmMeta map[string]any
	_ = json.Unmarshal([]byte(pmContent[0].(map[string]any)["text"].(string)), &pmMeta)
	tok, _ := pmMeta["token"].(string)
	if len(tok) != 32 {
		t.Fatalf("expected 32-char token, got %q", tok)
	}
	if vResp, err := http.Get(ts.URL + "/v/" + tok); err != nil || vResp.StatusCode != 200 {
		t.Fatalf("GET /v/%s failed: err=%v resp=%v", tok, err, vResp)
	} else {
		vResp.Body.Close()
	}

	// read_file on PNG should also return inline image block automatically
	rfImgRes := callRPC("tools/call", map[string]any{
		"name":      "read_file",
		"arguments": map[string]any{"path": pngPath},
	})
	rfContent := rfImgRes["result"].(map[string]any)["content"].([]any)
	if len(rfContent) < 2 || rfContent[1].(map[string]any)["type"] != "image" {
		t.Fatalf("expected read_file on PNG to return inline image block, got %+v", rfContent)
	}

	// 5. Verify log files were created and populated
	textLog, jsonlLog := log.LogFiles()
	if st, err := os.Stat(textLog); err != nil || st.Size() == 0 {
		t.Fatalf("text log missing or empty: %v", err)
	}
	if st, err := os.Stat(jsonlLog); err != nil || st.Size() == 0 {
		t.Fatalf("jsonl log missing or empty: %v", err)
	}

	// 6. Parallel checkpoint creation must NEVER collide even within the same millisecond
	var wg sync.WaitGroup
	ids := make([]string, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			fp := filepath.Join(tmp, fmt.Sprintf("par_%02d.txt", idx))
			res := callRPC("tools/call", map[string]any{
				"name":      "write_file",
				"arguments": map[string]any{"path": fp, "content": fmt.Sprintf("file %d 中文内容", idx)},
			})
			txt := res["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
			var parsed map[string]any
			_ = json.Unmarshal([]byte(txt), &parsed)
			ids[idx], _ = parsed["checkpoint_id"].(string)
		}(i)
	}
	wg.Wait()
	seenCP := map[string]bool{}
	for i, id := range ids {
		if id == "" {
			t.Fatalf("parallel write %d missing checkpoint_id", i)
		}
		if seenCP[id] {
			t.Fatalf("checkpoint_id collision detected under parallel writes: %s", id)
		}
		seenCP[id] = true
	}

	// 7. UTF-8 rune-safe truncation on large Chinese output
	_ = cfgMgr.Update(func(c *config.Config) { c.MaxOutputChars = 120 })
	cnBig := strings.Repeat("星海中文测试字符", 40) // 320 runes, 960 bytes
	cnPath := filepath.Join(tmp, "cn_big.txt")
	_ = os.WriteFile(cnPath, []byte(cnBig), 0o644)
	cnRes := callRPC("tools/call", map[string]any{
		"name":      "read_file",
		"arguments": map[string]any{"path": cnPath},
	})
	cnOut := cnRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !utf8.ValidString(cnOut) {
		t.Fatalf("truncated Chinese output produced invalid UTF-8!")
	}
	_ = cfgMgr.Update(func(c *config.Config) { c.MaxOutputChars = 60000 })

	// 8. git_action init -b main, checkout -b, branch -M
	gitDir := filepath.Join(tmp, "git_repo")
	_ = os.MkdirAll(gitDir, 0o755)
	_ = os.WriteFile(filepath.Join(gitDir, "a.txt"), []byte("hello\n"), 0o644)
	for _, tc := range []map[string]any{
		{"action": "init", "cwd": gitDir, "target": "main"},
		{"action": "add", "cwd": gitDir, "target": "."},
		{"action": "commit", "cwd": gitDir, "message": "init commit"},
		{"action": "checkout", "cwd": gitDir, "target": "feat/test", "create": true},
		{"action": "branch", "cwd": gitDir, "target": "feat/renamed", "rename": true},
	} {
		gr := callRPC("tools/call", map[string]any{"name": "git_action", "arguments": tc})
		if gr["result"].(map[string]any)["isError"] == true {
			t.Fatalf("git_action %v failed: %+v", tc, gr)
		}
	}
	gi := callRPC("tools/call", map[string]any{"name": "git_inspect", "arguments": map[string]any{"action": "branch", "cwd": gitDir}})
	giTxt := gi["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(giTxt, "* feat/renamed") || !strings.Contains(giTxt, "main") {
		t.Fatalf("unexpected git branches: %s", giTxt)
	}

	// 9. manage_process ports filter & Zero-Interference Foreground Protection lock
	mpPorts := callRPC("tools/call", map[string]any{"name": "manage_process", "arguments": map[string]any{"action": "ports", "port": 59999}})
	mpTxt := mpPorts["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(mpTxt, `"count": 0`) {
		t.Fatalf("expected count=0 for unused port 59999, got %s", mpTxt)
	}

	// Default allowForegroundInput=false MUST block physical desktop_input, clipboard set, and foreground show_window=true
	diLock := callRPC("tools/call", map[string]any{"name": "desktop_input", "arguments": map[string]any{"action": "move", "x": 10, "y": 10}})
	if diLock["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected desktop_input to be blocked when allowForegroundInput=false: %+v", diLock)
	}
	cbLock := callRPC("tools/call", map[string]any{"name": "desktop_clipboard", "arguments": map[string]any{"action": "set", "text": "blocked"}})
	if cbLock["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected desktop_clipboard(set) to be blocked when allowForegroundInput=false: %+v", cbLock)
	}
	swLock := callRPC("tools/call", map[string]any{"name": "manage_process", "arguments": map[string]any{"action": "start", "command": "notepad.exe", "show_window": true}})
	if swLock["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected manage_process(show_window=true) to be blocked when allowForegroundInput=false: %+v", swLock)
	}
}
