package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
)

func (b *Bundle) registerSandboxTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "sandbox_desktop",
		Description: "True OS-kernel-isolated hidden Windows Desktop Computer Use (WinSta0\\GeminiSandbox). Launches and operates real GUI apps & browsers in a completely separate virtual desktop with ZERO impact on the user's physical monitor, mouse cursor, keyboard, clipboard, or fullscreen games! Actions: status, launch, launch_browser, list_windows, inspect_controls, screenshot, interact, steps (up to 20 actions in 1 call), close_window, kill, close_all.",
		InputSchema: schemaObj(map[string]any{
			"action":          schemaStr("One of: status, launch, launch_browser, list_windows, inspect_controls, screenshot, interact, steps, close_window, kill, close_all"),
			"command":         schemaStr("Executable path or command to launch inside sandbox desktop (for launch)"),
			"args":            map[string]any{"type": "array", "description": "Arguments array (for launch)", "items": map[string]any{"type": "string"}},
			"cwd":             schemaStr("Working directory (for launch)"),
			"url":             schemaStr("Initial URL (for launch_browser)"),
			"filter":          schemaStr("Optional window title/process filter (for list_windows)"),
			"hwnd":            schemaInt("Target sandbox window HWND (for inspect_controls, screenshot, interact, close_window; omit in screenshot for full virtual desktop canvas)"),
			"child_hwnd":      schemaInt("Specific child control HWND from inspect_controls (for interact)"),
			"sub_action":      schemaStr("For interact: set_text, click, click_control, type_text, key, move_resize, close_window, sleep"),
			"control_text":    schemaStr("Optional child control text match (for interact click/set_text)"),
			"control_role":    schemaStr("Optional child control role match: button, edit, combobox, listbox (for interact)"),
			"text":            schemaStr("Unicode/Chinese text to set or type (for interact set_text / type_text)"),
			"key":             schemaStr("Key name like enter, tab, esc, f5 (for interact key)"),
			"x":               schemaInt("Coordinate X (for interact click or move_resize)"),
			"y":               schemaInt("Coordinate Y (for interact click or move_resize)"),
			"width":           schemaInt("Window width (for move_resize)"),
			"height":          schemaInt("Window height (for move_resize)"),
			"pid":             schemaInt("Sandbox process PID (for kill)"),
			"wait_ms":         schemaInt("Max ms to wait for launched GUI window to appear (for launch, default 1500)"),
			"grid":            schemaBool("Overlay coordinate grid on screenshot (default false)"),
			"max_width":       schemaInt("Max PNG width for screenshot transfer (default 1400, 0 = native)"),
			"save_path":       schemaStr("Optional file path to save sandbox screenshot PNG and auto-publish 1-click preview_url + visual_audit"),
			"publish_preview": schemaBool("Publish saved screenshot for 1-click preview URL (default true when save_path is set)"),
			"include_ocr":     schemaBool("Run offline WinRT OCR on the sandbox screenshot and return recognized lines (default false)"),
			"steps": map[string]any{
				"type":        "array",
				"description": "Batch macro array of up to 20 interact actions (each with action: set_text/click/click_control/type_text/key/move_resize/close_window/sleep and params) executed sequentially inside the isolated sandbox desktop",
				"items":       map[string]any{"type": "object"},
			},
		}, []string{"action"}),
		Annotations: writeAnnot("隔离虚拟桌面沙盒电脑操作（零前台影响）"),
		Handler:     b.handleSandboxDesktop,
	})
}

func (b *Bundle) handleSandboxDesktop(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	if b.sandbox == nil {
		return nil, errors.New("sandbox desktop manager is not initialized")
	}
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action", "status")))

	switch action {
	case "status":
		return mcp.JSONResult(b.sandbox.Status()), nil

	case "list_windows":
		wins, err := b.sandbox.ListWindows(strArg(args, "filter", ""))
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "desktop": `WinSta0\GeminiSandbox`, "count": len(wins), "windows": wins}), nil

	case "inspect_controls":
		hwnd := uintptr(intArg(args, "hwnd", 0))
		if hwnd == 0 {
			return nil, errors.New("hwnd is required (call action='list_windows' first)")
		}
		ctrls, err := b.sandbox.InspectControls(hwnd)
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "hwnd": hwnd, "count": len(ctrls), "controls": ctrls}), nil

	case "launch":
		cfg := b.cfgMgr.Get()
		if cfg.ReadOnlyMode || cfg.DisableShell {
			return nil, errors.New("sandbox launch disabled by server security policy")
		}
		bin := strings.TrimSpace(strArg(args, "command", ""))
		if bin == "" {
			return nil, errors.New("command is required for launch")
		}
		cwd, err := b.guard.ResolvePath(strArg(args, "cwd", cfg.DefaultWorkspaceDir), false)
		if err != nil {
			return nil, err
		}
		var cargs []string
		if raw, ok := args["args"].([]any); ok {
			for _, v := range raw {
				cargs = append(cargs, fmt.Sprint(v))
			}
		}
		waitMs := intArg(args, "wait_ms", 1500)
		pid, wins, err := b.sandbox.Launch(bin, cargs, cwd, waitMs)
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{
			"ok":       true,
			"desktop":  `WinSta0\GeminiSandbox`,
			"pid":      pid,
			"command":  filepath.Base(bin),
			"windows":  wins,
			"isolated": true,
		}), nil

	case "launch_browser":
		cfg := b.cfgMgr.Get()
		if cfg.ReadOnlyMode || cfg.DisableShell {
			return nil, errors.New("sandbox browser launch disabled by server security policy")
		}
		bin := findChromiumBinary()
		if bin == "" {
			return nil, errors.New("no Chrome/Edge executable found on this PC")
		}
		profileDir := filepath.Join(b.cfgMgr.DataDir(), "browser-profile")
		port := cfg.ChromeDebugPort()
		pid, err := b.sandbox.LaunchChrome(bin, profileDir, port, strArg(args, "url", "about:blank"))
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{
			"ok":        true,
			"desktop":   `WinSta0\GeminiSandbox`,
			"pid":       pid,
			"cdp_port":  port,
			"isolated":  true,
			"hint":      fmt.Sprintf("Full GPU Chrome is running strictly inside the hidden WinSta0\\GeminiSandbox desktop. Use browser_control normally — it will connect to port %d with ZERO foreground window on the user's screen!", port),
		}), nil

	case "screenshot":
		hwnd := uintptr(intArg(args, "hwnd", 0))
		grid := boolArg(args, "grid", false)
		maxW := intArg(args, "max_width", 1400)
		saveRaw := strings.TrimSpace(strArg(args, "save_path", ""))
		publishPreview := boolArg(args, "publish_preview", saveRaw != "")
		includeOCR := boolArg(args, "include_ocr", false)

		var savePath string
		if saveRaw != "" {
			var err error
			savePath, err = b.guard.ResolvePath(saveRaw, true)
			if err != nil {
				return nil, err
			}
			if err := os.MkdirAll(filepath.Dir(savePath), 0o755); err != nil {
				return nil, err
			}
		}

		pngBytes, w, h, err := b.sandbox.CaptureCanvas(hwnd, grid, maxW)
		if err != nil {
			return nil, err
		}
		return b.buildWindowCaptureResult(ctx, pngBytes, w, h, savePath, publishPreview, includeOCR, "sandbox_desktop", hwnd)

	case "interact":
		if b.cfgMgr.Get().ReadOnlyMode {
			return nil, errors.New("sandbox interact disabled in readOnlyMode")
		}
		hwnd := uintptr(intArg(args, "hwnd", 0))
		subAct := strings.TrimSpace(strArg(args, "sub_action", ""))
		if subAct == "" {
			return nil, errors.New("sub_action is required for interact (e.g. set_text, click, click_control, type_text, key, move_resize, close_window)")
		}
		res, err := b.sandbox.Interact(hwnd, subAct, args)
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(res), nil

	case "steps":
		if b.cfgMgr.Get().ReadOnlyMode {
			return nil, errors.New("sandbox steps disabled in readOnlyMode")
		}
		rawSteps, ok := args["steps"].([]any)
		if !ok || len(rawSteps) == 0 {
			return nil, errors.New("steps array is required")
		}
		if len(rawSteps) > 20 {
			return nil, errors.New("maximum 20 steps allowed per sandbox_desktop call")
		}
		defaultHWND := uintptr(intArg(args, "hwnd", 0))
		results := make([]map[string]any, 0, len(rawSteps))
		for i, item := range rawSteps {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("step[%d] must be an object", i)
			}
			stepAct := strArg(m, "action", strArg(m, "sub_action", ""))
			stepHWND := uintptr(intArg(m, "hwnd", int(defaultHWND)))
			res, err := b.sandbox.Interact(stepHWND, stepAct, m)
			if err != nil {
				return nil, fmt.Errorf("step[%d] (%s) failed: %w", i, stepAct, err)
			}
			res["step"] = i + 1
			results = append(results, res)
		}
		return mcp.JSONResult(map[string]any{"ok": true, "isolated": true, "stepsExecuted": len(results), "results": results}), nil

	case "close_window":
		hwnd := uintptr(intArg(args, "hwnd", 0))
		res, err := b.sandbox.Interact(hwnd, "close_window", args)
		if err != nil {
			return nil, err
		}
		return mcp.JSONResult(res), nil

	case "kill":
		pid := uint32(intArg(args, "pid", 0))
		if err := b.sandbox.KillPID(pid); err != nil {
			return nil, err
		}
		return mcp.JSONResult(map[string]any{"ok": true, "killed_pid": pid}), nil

	case "close_all":
		killed := b.sandbox.CloseAll()
		return mcp.JSONResult(map[string]any{"ok": true, "killed_processes": killed}), nil

	default:
		return nil, fmt.Errorf("unknown sandbox_desktop action: %s", action)
	}
}

func (b *Bundle) buildWindowCaptureResult(
	ctx context.Context,
	pngBytes []byte,
	w, h int,
	savePath string,
	publishPreview bool,
	includeOCR bool,
	source string,
	hwnd uintptr,
) (*mcp.ToolResult, error) {
	payload := map[string]any{
		"ok":         true,
		"source":     source,
		"isolated":   true,
		"resolution": fmt.Sprintf("%dx%d", w, h),
		"png_bytes":  len(pngBytes),
	}
	if hwnd != 0 {
		payload["hwnd"] = hwnd
	}

	if savePath != "" {
		if err := os.WriteFile(savePath, pngBytes, 0o644); err != nil {
			return nil, err
		}
		payload["saved_path"] = savePath
		if insp, err := media.InspectImageWithOptions(ctx, savePath, 1400, true, 40); err == nil && insp != nil {
			if insp.Audit != nil {
				payload["visual_audit"] = insp.Audit
			}
		}
		if publishPreview && b.media != nil {
			if item, err := b.media.Register(savePath, filepath.Base(savePath), w, h, ""); err == nil {
				urls := b.media.BuildURLs(item)
				primary := urls.PublicView
				if primary == "" {
					primary = urls.LocalView
				}
				payload["preview_url"] = primary
				payload["local_preview_url"] = urls.LocalView
				payload["markdown_preview"] = fmt.Sprintf("[高清预览截图：%s](%s) · [本机打开 / 定位文件夹](%s)", item.Title, primary, urls.LocalView)
			}
		}
	} else if includeOCR {
		tmpPNG := filepath.Join(b.cfgMgr.DataDir(), fmt.Sprintf("bg-ocr-%d.png", nextUniqueSeq()))
		if os.WriteFile(tmpPNG, pngBytes, 0o600) == nil {
			defer os.Remove(tmpPNG)
			if insp, err := media.InspectImageWithOptions(ctx, tmpPNG, 1400, true, 60); err == nil && insp != nil && insp.Audit != nil {
				payload["visual_audit"] = insp.Audit
			}
		}
	}

	cfg := b.cfgMgr.Get()
	outBytes, outMIME := media.CompressImageBytes(pngBytes, "image/png")
	outB64 := base64.StdEncoding.EncodeToString(outBytes)
	if strings.TrimSpace(cfg.VisionAPIKey) != "" || strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" {
		if rev, err := media.ReviewWithVisionAPI(ctx, cfg.VisionAPIKey, cfg.VisionModel, "image", outB64, outMIME); rev != "" {
			payload["ai_vision_review"] = rev
		} else if err != nil {
			payload["ai_vision_error"] = err.Error()
		}
	}

	rawJSON, _ := json.MarshalIndent(payload, "", "  ")
	return &mcp.ToolResult{
		Content: []mcp.ContentItem{
			{Type: "text", Text: string(rawJSON)},
			{Type: "image", Data: outB64, MimeType: outMIME},
		},
	}, nil
}
