//go:build windows

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/sandbox"
)

var (
	procEnumChildWindowsBg = user32.NewProc("EnumChildWindows")
	procGetClassNameBgW    = user32.NewProc("GetClassNameW")
	procSendMessageBgW     = user32.NewProc("SendMessageW")
	procPostMessageBgW     = user32.NewProc("PostMessageW")
	procScreenToClientBg   = user32.NewProc("ScreenToClient")
	procIsIconicBg         = user32.NewProc("IsIconic")
)

func (b *Bundle) registerWindowBgTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "window_control",
		Description: "Zero-Interference Background Window Computer Use for ANY existing Windows desktop window by HWND (works even behind fullscreen games without moving the physical mouse, stealing focus, or overwriting the clipboard!). Uses native PrintWindow(PW_RENDERFULLCONTENT) for direct per-window screenshots + Windows UI Automation (Invoke/Value/Toggle/SelectionItem/Text patterns) & Win32 control messages. Actions: inspect, screenshot, click, set_text, get_text, toggle, close.",
		InputSchema: schemaObj(map[string]any{
			"action":          schemaStr("One of: inspect, screenshot, click, set_text, get_text, toggle, close"),
			"hwnd":            schemaInt("Target window HWND from desktop_list_windows"),
			"name":            schemaStr("Target UIA control Name substring (for click, set_text, get_text, toggle)"),
			"automation_id":   schemaStr("Target UIA AutomationId exact match (for click, set_text, get_text, toggle)"),
			"control_type":    schemaStr("Optional UIA ControlType filter e.g. Button, Edit, CheckBox, TabItem, MenuItem, Document, Text"),
			"child_hwnd":      schemaInt("Optional direct Win32 child HWND fallback (for click, set_text)"),
			"text":            schemaStr("Unicode/Chinese text to write into control (for set_text)"),
			"max_controls":    schemaInt("Max UIA controls to return in inspect (default 80, max 200)"),
			"max_width":       schemaInt("Max PNG width for screenshot (default 1400, 0 = native)"),
			"save_path":       schemaStr("Optional file path to save per-window screenshot PNG with auto preview_url + visual_audit"),
			"publish_preview": schemaBool("Publish saved screenshot for 1-click preview URL (default true when save_path is set)"),
			"include_ocr":     schemaBool("Run offline WinRT OCR strictly on this window's captured image (default false)"),
		}, []string{"action", "hwnd"}),
		Annotations: writeAnnot("零干扰后台窗口控制（UIA + PrintWindow）"),
		Handler:     b.handleWindowControl,
	})
}

func (b *Bundle) handleWindowControl(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action", "")))
	hwnd := uintptr(intArg(args, "hwnd", 0))
	if hwnd == 0 {
		return nil, errors.New("hwnd is required (get it from desktop_list_windows)")
	}

	switch action {
	case "screenshot":
		if iconic, _, _ := procIsIconicBg.Call(hwnd); iconic != 0 {
			return mcp.JSONResult(map[string]any{
				"ok":                 false,
				"hwnd":               hwnd,
				"is_minimized":       true,
				"foreground_touched": false,
				"error":              "Target window is minimized (iconic). Windows does not render minimized window pixels; use sandbox_desktop for background GUI apps or inspect non-minimized background windows.",
			}), nil
		}
		saveRaw := strings.TrimSpace(strArg(args, "save_path", ""))
		publishPreview := boolArg(args, "publish_preview", saveRaw != "")
		includeOCR := boolArg(args, "include_ocr", false)
		maxW := intArg(args, "max_width", 1400)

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

		img, _, err := sandbox.CaptureWindowRGBA(hwnd)
		if err != nil {
			return nil, err
		}
		origW, origH := img.Bounds().Dx(), img.Bounds().Dy()
		scaled := downscaleRGBA(img, maxW)
		var buf bytes.Buffer
		enc := png.Encoder{CompressionLevel: png.BestSpeed}
		if err := enc.Encode(&buf, scaled); err != nil {
			return nil, err
		}
		return b.buildWindowCaptureResult(ctx, buf.Bytes(), origW, origH, savePath, publishPreview, includeOCR, "window_printwindow", hwnd)

	case "inspect":
		maxCtrl := intArg(args, "max_controls", 80)
		if maxCtrl <= 0 {
			maxCtrl = 80
		}
		if maxCtrl > 200 {
			maxCtrl = 200
		}
		return b.runUIAInspect(ctx, hwnd, maxCtrl)

	case "click", "invoke", "toggle", "set_text", "get_text":
		if action != "get_text" && b.cfgMgr.Get().ReadOnlyMode {
			return nil, errors.New("window_control write actions disabled in readOnlyMode")
		}
		return b.runUIAAction(ctx, hwnd, action, args)

	case "close":
		if b.cfgMgr.Get().ReadOnlyMode {
			return nil, errors.New("window_control close disabled in readOnlyMode")
		}
		const wmClose = 0x0010
		_, _, _ = procPostMessageBgW.Call(hwnd, wmClose, 0, 0)
		return mcp.JSONResult(map[string]any{"ok": true, "action": "close", "hwnd": hwnd, "method": "WM_CLOSE", "foreground_touched": false}), nil

	default:
		return nil, fmt.Errorf("unknown window_control action: %s", action)
	}
}

func runUIAHelperPS(ctx context.Context, script string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encodePSUTF16LE(script))
	hideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("UIA execution failed: %w\n%s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(strings.TrimPrefix(stdout.String(), "\xef\xbb\xbf")), nil
}

func (b *Bundle) runUIAInspect(ctx context.Context, hwnd uintptr, maxControls int) (*mcp.ToolResult, error) {
	ps := fmt.Sprintf(`
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$win = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr]%d)
if (-not $win) { Write-Output '{"ok":false,"error":"window handle not accessible via UIA"}'; exit 0 }
$desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
$items = New-Object System.Collections.ArrayList
$idx = 0
foreach ($el in $desc) {
  if ($items.Count -ge %d) { break }
  try {
    $c = $el.Current
    $ct = ($c.ControlType.ProgrammaticName -replace '^ControlType\.', '')
    $name = [string]$c.Name
    $aid = [string]$c.AutomationId
    $pats = @()
    foreach ($p in $el.GetSupportedPatterns()) {
      $pn = $p.ProgrammaticName -replace 'PatternIdentifiers\.Pattern$',''
      if ($pn -in @('Invoke','Value','Toggle','SelectionItem','Text','ExpandCollapse','Scroll')) { $pats += $pn }
    }
    if ($name -eq '' -and $aid -eq '' -and $pats.Count -eq 0) { continue }
    $val = ''
    try {
      if ($pats -contains 'Value') {
        $vp = $el.GetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern)
        $val = [string]$vp.Current.Value
        if ($val.Length -gt 120) { $val = $val.Substring(0, 120) + '...' }
      }
    } catch {}
    $r = $c.BoundingRectangle
    $cx = 0; $cy = 0
    if (-not $r.IsEmpty -and -not [double]::IsInfinity($r.Left) -and -not [double]::IsInfinity($r.Top)) {
      $cx = [int]($r.Left + $r.Width / 2)
      $cy = [int]($r.Top + $r.Height / 2)
    }
    $idx++
    $null = $items.Add([pscustomobject]@{
      index = $idx
      control_type = $ct
      name = $name
      automation_id = $aid
      value = $val
      patterns = $pats
      child_hwnd = [int]$c.NativeWindowHandle
      enabled = [bool]$c.IsEnabled
      cx = $cx
      cy = $cy
    })
  } catch {}
}
$out = [pscustomobject]@{
  ok = $true
  hwnd = %d
  window_name = [string]$win.Current.Name
  foreground_touched = $false
  total_descendants = $desc.Count
  count = $items.Count
  controls = @($items)
}
$out | ConvertTo-Json -Depth 5 -Compress
`, hwnd, maxControls, hwnd)

	raw, err := runUIAHelperPS(ctx, ps)
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		return mcp.JSONResult(parsed), nil
	}
	return mcp.TextResult(raw), nil
}

func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func (b *Bundle) runUIAAction(ctx context.Context, hwnd uintptr, action string, args map[string]any) (*mcp.ToolResult, error) {
	name := strings.TrimSpace(strArg(args, "name", ""))
	autoID := strings.TrimSpace(strArg(args, "automation_id", ""))
	ctrlType := strings.TrimSpace(strArg(args, "control_type", ""))
	childHWND := uintptr(intArg(args, "child_hwnd", 0))
	text := strArg(args, "text", "")

	// Fast native Win32 path if direct child_hwnd is provided for click/set_text
	if childHWND != 0 && (action == "set_text" || action == "click" || action == "invoke") {
		if action == "set_text" {
			ptr, _ := syscall.UTF16PtrFromString(text)
			_, _, _ = procSendMessageBgW.Call(childHWND, 0x000C, 0, uintptr(unsafe.Pointer(ptr))) // WM_SETTEXT
			return mcp.JSONResult(map[string]any{"ok": true, "action": "set_text", "hwnd": hwnd, "child_hwnd": childHWND, "method": "WM_SETTEXT", "foreground_touched": false}), nil
		}
		clsBuf := make([]uint16, 128)
		n, _, _ := procGetClassNameBgW.Call(childHWND, uintptr(unsafe.Pointer(&clsBuf[0])), 128)
		cls := strings.ToLower(syscall.UTF16ToString(clsBuf[:n]))
		if strings.Contains(cls, "button") {
			_, _, _ = procSendMessageBgW.Call(childHWND, 0x00F5, 0, 0) // BM_CLICK
			return mcp.JSONResult(map[string]any{"ok": true, "action": "click", "hwnd": hwnd, "child_hwnd": childHWND, "method": "BM_CLICK", "foreground_touched": false}), nil
		}
		_, _, _ = procPostMessageBgW.Call(childHWND, 0x0201, 1, 0x00050005)
		_, _, _ = procPostMessageBgW.Call(childHWND, 0x0202, 0, 0x00050005)
		return mcp.JSONResult(map[string]any{"ok": true, "action": "click", "hwnd": hwnd, "child_hwnd": childHWND, "method": "PostMessage", "foreground_touched": false}), nil
	}

	ps := fmt.Sprintf(`
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes
$win = [System.Windows.Automation.AutomationElement]::FromHandle([IntPtr]%d)
if (-not $win) { Write-Output '{"ok":false,"error":"window handle not accessible"}'; exit 0 }
$wantName = %s
$wantAid = %s
$wantType = %s
$act = %s
$wantText = %s

$desc = $win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
$target = $null
foreach ($el in $desc) {
  try {
    $c = $el.Current
    $ct = ($c.ControlType.ProgrammaticName -replace '^ControlType\.', '')
    if ($wantAid -ne '' -and $c.AutomationId -ne $wantAid) { continue }
    if ($wantType -ne '' -and $ct -ine $wantType) { continue }
    if ($wantName -ne '' -and ([string]$c.Name).ToLower().IndexOf($wantName.ToLower()) -lt 0) { continue }
    $target = $el
    break
  } catch {}
}
if (-not $target) {
  Write-Output ('{"ok":false,"error":"no matching UIA control found (call window_control inspect first)","foreground_touched":false}')
  exit 0
}
$tc = $target.Current
$tName = [string]$tc.Name
$tType = ($tc.ControlType.ProgrammaticName -replace '^ControlType\.', '')
$tHwnd = [int]$tc.NativeWindowHandle

if ($act -eq 'get_text') {
  $val = ''
  try { $val = $target.GetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern).Current.Value } catch {}
  if ($val -eq '') { try { $val = $target.GetCurrentPattern([System.Windows.Automation.TextPattern]::Pattern).DocumentRange.GetText(8000) } catch {} }
  if ($val -eq '') { $val = $tName }
  [pscustomobject]@{ ok=$true; action='get_text'; control_name=$tName; control_type=$tType; text=$val; foreground_touched=$false } | ConvertTo-Json -Compress
  exit 0
}

if ($act -eq 'set_text') {
  try {
    $vp = $target.GetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern)
    $vp.SetValue($wantText)
    [pscustomobject]@{ ok=$true; action='set_text'; method='UIA.ValuePattern'; control_name=$tName; control_type=$tType; chars=$wantText.Length; foreground_touched=$false } | ConvertTo-Json -Compress
    exit 0
  } catch {
    [pscustomobject]@{ ok=$false; action='set_text'; error=$_.Exception.Message; child_hwnd=$tHwnd; foreground_touched=$false } | ConvertTo-Json -Compress
    exit 0
  }
}

if ($act -eq 'toggle') {
  $tp = $target.GetCurrentPattern([System.Windows.Automation.TogglePattern]::Pattern)
  $tp.Toggle()
  [pscustomobject]@{ ok=$true; action='toggle'; method='UIA.TogglePattern'; control_name=$tName; state=[string]$tp.Current.ToggleState; foreground_touched=$false } | ConvertTo-Json -Compress
  exit 0
}

# click / invoke: try InvokePattern -> TogglePattern -> SelectionItemPattern -> ExpandCollapsePattern
$method = ''
try { $target.GetCurrentPattern([System.Windows.Automation.InvokePattern]::Pattern).Invoke(); $method='UIA.InvokePattern' } catch {}
if ($method -eq '') { try { $target.GetCurrentPattern([System.Windows.Automation.SelectionItemPattern]::Pattern).Select(); $method='UIA.SelectionItemPattern' } catch {} }
if ($method -eq '') { try { $target.GetCurrentPattern([System.Windows.Automation.TogglePattern]::Pattern).Toggle(); $method='UIA.TogglePattern' } catch {} }
if ($method -eq '') { try { $ec = $target.GetCurrentPattern([System.Windows.Automation.ExpandCollapsePattern]::Pattern); if ($ec.Current.ExpandCollapseState -eq 'Collapsed') { $ec.Expand() } else { $ec.Collapse() }; $method='UIA.ExpandCollapsePattern' } catch {} }
if ($method -ne '') {
  [pscustomobject]@{ ok=$true; action='click'; method=$method; control_name=$tName; control_type=$tType; child_hwnd=$tHwnd; foreground_touched=$false } | ConvertTo-Json -Compress
} else {
  [pscustomobject]@{ ok=$false; action='click'; error='Control does not expose Invoke/Selection/Toggle pattern'; control_name=$tName; control_type=$tType; child_hwnd=$tHwnd; foreground_touched=$false } | ConvertTo-Json -Compress
}
`, hwnd, psQuote(name), psQuote(autoID), psQuote(ctrlType), psQuote(action), psQuote(text))

	raw, err := runUIAHelperPS(ctx, ps)
	if err != nil {
		return nil, err
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) == nil {
		return mcp.JSONResult(parsed), nil
	}
	return mcp.TextResult(raw), nil
}
