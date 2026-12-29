//go:build windows

package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
	"gemini-mcp-hub/internal/sandbox"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = user32.NewProc("GetWindowTextLengthW")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procIsIconic                 = user32.NewProc("IsIconic")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procShowWindow               = user32.NewProc("ShowWindow")
	procSetCursorPos             = user32.NewProc("SetCursorPos")
	procSendInput                = user32.NewProc("SendInput")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
	procGetDC                    = user32.NewProc("GetDC")
	procReleaseDC                = user32.NewProc("ReleaseDC")
	procOpenClipboard            = user32.NewProc("OpenClipboard")
	procCloseClipboard           = user32.NewProc("CloseClipboard")
	procEmptyClipboard           = user32.NewProc("EmptyClipboard")
	procGetClipboardData         = user32.NewProc("GetClipboardData")
	procSetClipboardData         = user32.NewProc("SetClipboardData")
	procSetProcessDPIAware       = user32.NewProc("SetProcessDPIAware")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procGetDIBits              = gdi32.NewProc("GetDIBits")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")

	procGlobalAlloc              = kernel32.NewProc("GlobalAlloc")
	procGlobalLock               = kernel32.NewProc("GlobalLock")
	procGlobalUnlock             = kernel32.NewProc("GlobalUnlock")
	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
	procQueryFullProcessImageW   = kernel32.NewProc("QueryFullProcessImageNameW")
	procGetDiskFreeSpaceExW      = kernel32.NewProc("GetDiskFreeSpaceExW")
	procGetLogicalDrives         = kernel32.NewProc("GetLogicalDrives")
	procSetThreadExecutionState  = kernel32.NewProc("SetThreadExecutionState")
	procGetCurrentProcess        = kernel32.NewProc("GetCurrentProcess")
	procGetCurrentThreadId       = kernel32.NewProc("GetCurrentThreadId")
	procSetProcessWorkingSetSize = kernel32.NewProc("SetProcessWorkingSetSize")
	procLstrlenW                 = kernel32.NewProc("lstrlenW")
	procRtlMoveMemory            = kernel32.NewProc("RtlMoveMemory")
)

func TrimWorkingSet() {
	h, _, _ := procGetCurrentProcess.Call()
	if h != 0 {
		neg := ^uintptr(0)
		_, _, _ = procSetProcessWorkingSetSize.Call(h, neg, neg)
	}
}

func init() {
	_, _, _ = procSetProcessDPIAware.Call()
}

func SetPreventSleep(enable bool) {
	const esContinuous = 0x80000000
	const esSystemRequired = 0x00000001
	if enable {
		_, _, _ = procSetThreadExecutionState.Call(uintptr(esContinuous | esSystemRequired))
	} else {
		_, _, _ = procSetThreadExecutionState.Call(uintptr(esContinuous))
	}
}

type rect struct {
	Left, Top, Right, Bottom int32
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type mouseInput struct {
	Dx          int32
	Dy          int32
	MouseData   uint32
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

type keybdInput struct {
	WVk         uint16
	WScan       uint16
	DwFlags     uint32
	Time        uint32
	DwExtraInfo uintptr
}

type inputUnion struct {
	Type uint32
	_    uint32
	Data [32]byte
}

func listWindowsDisks() []map[string]any {
	mask, _, _ := procGetLogicalDrives.Call()
	var disks []map[string]any
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		drive := fmt.Sprintf("%c:\\", 'A'+i)
		p, _ := syscall.UTF16PtrFromString(drive)
		var freeBytes, totalBytes, availBytes uint64
		r, _, _ := procGetDiskFreeSpaceExW.Call(
			uintptr(unsafe.Pointer(p)),
			uintptr(unsafe.Pointer(&availBytes)),
			uintptr(unsafe.Pointer(&totalBytes)),
			uintptr(unsafe.Pointer(&freeBytes)),
		)
		if r != 0 && totalBytes > 0 {
			disks = append(disks, map[string]any{
				"drive":   drive,
				"totalGB": fmt.Sprintf("%.1f", float64(totalBytes)/(1024*1024*1024)),
				"freeGB":  fmt.Sprintf("%.1f", float64(freeBytes)/(1024*1024*1024)),
			})
		}
	}
	return disks
}

func (b *Bundle) registerDesktopTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "desktop_list_windows",
		Description: "List visible Windows desktop windows with HWND, title, process name, PID, screen coordinates, is_foreground, is_minimized, and z_order (native Win32, zero shell overhead), plus top-level foreground window summary.",
		InputSchema: schemaObj(map[string]any{
			"filter": schemaStr("Optional title/process substring filter"),
		}, nil),
		Annotations: readOnlyAnnot("列出桌面窗口"),
		Handler:     b.handleDesktopListWindows,
	})

	s.Register(&mcp.ToolDef{
		Name:        "desktop_screenshot",
		Description: "Capture a live PNG screenshot of a specific background window by hwnd (using zero-focus PrintWindow — works even behind fullscreen games!) OR the Windows desktop / cropped region. Supports grid=true, save_path, publish_preview, and include_ocr=true.",
		InputSchema: schemaObj(map[string]any{
			"hwnd":            schemaInt("RECOMMENDED: Target window HWND for zero-focus background PrintWindow capture (works even behind fullscreen games without disturbing the user!)"),
			"x":               schemaInt("Optional crop X coordinate in native screen pixels (ignored when hwnd is set)"),
			"y":               schemaInt("Optional crop Y coordinate in native screen pixels (ignored when hwnd is set)"),
			"width":           schemaInt("Optional crop width (0 = full screen)"),
			"height":          schemaInt("Optional crop height (0 = full screen)"),
			"grid":            schemaBool("Overlay true-screen-coordinate ruler grid (default true)"),
			"max_width":       schemaInt("Downscale wide HiDPI screenshots for fast transfer (default 1400, 0 = original size)"),
			"save_path":       schemaStr("Optional file path to save the PNG screenshot directly on disk"),
			"publish_preview": schemaBool("Register saved screenshot for 1-click Preview URL (default true when save_path is set)"),
			"include_ocr":     schemaBool("Also run offline WinRT OCR on the captured window/region and attach recognized text + coordinates (default false)"),
		}, nil),
		Annotations: readOnlyAnnot("截取窗口（后台 PrintWindow）或桌面截图"),
		Handler:     b.handleDesktopScreenshot,
	})

	s.Register(&mcp.ToolDef{
		Name:        "desktop_ocr_find",
		Description: "Run offline Windows WinRT OCR on the full screen or an optional cropped region (x, y, width, height) and return recognized text lines with their exact native screen center coordinates (cx, cy).",
		InputSchema: schemaObj(map[string]any{
			"query":  schemaStr("Optional text substring to filter matching lines"),
			"x":      schemaInt("Optional crop X coordinate in native screen pixels"),
			"y":      schemaInt("Optional crop Y coordinate in native screen pixels"),
			"width":  schemaInt("Optional crop width (0 = full screen)"),
			"height": schemaInt("Optional crop height (0 = full screen)"),
		}, nil),
		Annotations: readOnlyAnnot("离线桌面 OCR 文字识别"),
		Handler:     b.handleDesktopOCR,
	})

	s.Register(&mcp.ToolDef{
		Name:        "desktop_input",
		Description: "Physical foreground mouse/keyboard input (LOCKED by default for Zero-Interference Protection so user's active screen/games are never disturbed! Prefer browser_control, sandbox_desktop, or window_control instead; only works when user explicitly enables 'Allow Foreground Input' in Admin UI).",
		InputSchema: schemaObj(map[string]any{
			"action":              schemaStr("Single action: click, double_click, right_click, move, drag, scroll, type_text, hotkey, focus_window, sleep (omit when using steps)"),
			"x":                   schemaInt("Screen X pixel coordinate"),
			"y":                   schemaInt("Screen Y pixel coordinate"),
			"to_x":                schemaInt("End X coordinate (for drag)"),
			"to_y":                schemaInt("End Y coordinate (for drag)"),
			"delta":               schemaInt("Scroll notches (positive=up, negative=down, default -3)"),
			"text":                schemaStr("Unicode text to type (for type_text)"),
			"keys":                schemaStr("Hotkey combo like 'ctrl+c', 'ctrl+shift+s', 'alt+tab', 'enter' (for hotkey)"),
			"hwnd":                schemaInt("Window handle HWND (for focus_window)"),
			"ms":                  schemaInt("Sleep duration in milliseconds (for sleep, max 10000)"),
			"steps":               map[string]any{"type": "array", "description": "Optional multi-step GUI macro array of action objects (max 20 steps) executed sequentially in 1 round-trip"},
			"abort_on_focus_fail": schemaBool("When using steps, abort remaining steps immediately if focus_window fails to acquire foreground focus (default true)"),
			"screenshot_after":    schemaBool("Capture and attach a coordinate-grid screenshot after executing actions (default false)"),
		}, nil),
		Annotations: writeAnnot("桌面电脑操作（鼠标/键盘/宏）"),
		Handler:     b.handleDesktopInput,
	})

	s.Register(&mcp.ToolDef{
		Name:        "desktop_clipboard",
		Description: "Get or set Windows clipboard text natively.",
		InputSchema: schemaObj(map[string]any{
			"action": schemaStr("'get' or 'set'"),
			"text":   schemaStr("Text to place on clipboard (for 'set')"),
		}, []string{"action"}),
		Annotations: writeAnnot("读写剪贴板"),
		Handler:     b.handleDesktopClipboard,
	})
}

func getProcessName(pid uint32) string {
	const processQueryLimitedInfo = 0x1000
	h, _, _ := procOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer procCloseHandle.Call(h)
	buf := make([]uint16, 512)
	size := uint32(len(buf))
	r, _, _ := procQueryFullProcessImageW.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(buf[:size]))
}

func getWindowTitleAndProc(hwnd uintptr) (string, string, uint32) {
	if hwnd == 0 {
		return "", "", 0
	}
	var title string
	if length, _, _ := procGetWindowTextLengthW.Call(hwnd); length > 0 {
		buf := make([]uint16, length+1)
		_, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), length+1)
		title = syscall.UTF16ToString(buf)
	}
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return title, getProcessName(pid), pid
}

func (b *Bundle) handleDesktopListWindows(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	filter := strings.ToLower(strings.TrimSpace(strArg(args, "filter", "")))
	fgHWND, _, _ := procGetForegroundWindow.Call()
	fgTitle, fgProc, fgPID := getWindowTitleAndProc(fgHWND)

	type winInfo struct {
		HWND         uintptr `json:"hwnd"`
		Title        string  `json:"title"`
		Process      string  `json:"process"`
		PID          uint32  `json:"pid"`
		X            int32   `json:"x"`
		Y            int32   `json:"y"`
		Width        int32   `json:"width"`
		Height       int32   `json:"height"`
		IsForeground bool    `json:"is_foreground"`
		IsMinimized  bool    `json:"is_minimized"`
		ZOrder       int     `json:"z_order"`
	}
	wins := make([]winInfo, 0)
	zOrder := 0
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		length, _, _ := procGetWindowTextLengthW.Call(hwnd)
		if length == 0 {
			return 1
		}
		buf := make([]uint16, length+1)
		_, _, _ = procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), length+1)
		title := syscall.UTF16ToString(buf)
		if strings.TrimSpace(title) == "" {
			return 1
		}
		var rc rect
		_, _, _ = procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		w := rc.Right - rc.Left
		h := rc.Bottom - rc.Top
		if w <= 0 || h <= 0 {
			return 1
		}
		curZ := zOrder
		zOrder++
		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		procName := getProcessName(pid)
		if filter != "" && !strings.Contains(strings.ToLower(title), filter) && !strings.Contains(strings.ToLower(procName), filter) {
			return 1
		}
		iconic, _, _ := procIsIconic.Call(hwnd)
		wins = append(wins, winInfo{
			HWND:         hwnd,
			Title:        title,
			Process:      procName,
			PID:          pid,
			X:            rc.Left,
			Y:            rc.Top,
			Width:        w,
			Height:       h,
			IsForeground: hwnd == fgHWND,
			IsMinimized:  iconic != 0,
			ZOrder:       curZ,
		})
		return 1
	})
	_, _, _ = procEnumWindows.Call(cb, 0)
	return mcp.JSONResult(map[string]any{
		"count": len(wins),
		"foreground": map[string]any{
			"hwnd":    fgHWND,
			"title":   fgTitle,
			"process": fgProc,
			"pid":     fgPID,
		},
		"windows": wins,
	}), nil
}

func captureScreenRGBA(x, y, w, h int) (*image.RGBA, int, int, int, int, error) {
	sw, _, _ := procGetSystemMetrics.Call(0) // SM_CXSCREEN
	sh, _, _ := procGetSystemMetrics.Call(1) // SM_CYSCREEN
	screenW, screenH := int(sw), int(sh)
	if screenW <= 0 || screenH <= 0 {
		return nil, 0, 0, 0, 0, errors.New("unable to query screen resolution")
	}
	if w <= 0 || x+w > screenW {
		w = screenW - x
	}
	if h <= 0 || y+h > screenH {
		h = screenH - y
	}
	if x < 0 || y < 0 || w <= 0 || h <= 0 {
		return nil, 0, 0, 0, 0, errors.New("invalid capture bounds")
	}

	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil, 0, 0, 0, 0, errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, 0, 0, 0, 0, errors.New("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	hbm, _, _ := procCreateCompatibleBitmap.Call(hdcScreen, uintptr(w), uintptr(h))
	if hbm == 0 {
		return nil, 0, 0, 0, 0, errors.New("CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(hbm)

	oldObj, _, _ := procSelectObject.Call(hdcMem, hbm)
	defer procSelectObject.Call(hdcMem, oldObj)

	const srccopy = 0x00CC0020
	r, _, err := procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcScreen, uintptr(x), uintptr(y), srccopy)
	if r == 0 {
		return nil, 0, 0, 0, 0, fmt.Errorf("BitBlt failed: %v", err)
	}

	bi := bitmapInfoHeader{
		BiSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		BiWidth:       int32(w),
		BiHeight:      -int32(h),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: 0,
	}
	pix := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(hdcMem, hbm, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if lines == 0 {
		return nil, 0, 0, 0, 0, errors.New("GetDIBits failed")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(pix); i += 4 {
		img.Pix[i] = pix[i+2]
		img.Pix[i+1] = pix[i+1]
		img.Pix[i+2] = pix[i]
		img.Pix[i+3] = 255
	}
	return img, w, h, screenW, screenH, nil
}

func downscaleRGBA(src *image.RGBA, maxW int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if maxW <= 0 || sw <= maxW {
		return src
	}
	dw := maxW
	dh := (sh * dw) / sw
	if dh < 1 {
		dh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy := (y * sh) / dh
		srcRow := sy * src.Stride
		dstRow := y * dst.Stride
		for x := 0; x < dw; x++ {
			sx := (x * sw) / dw
			si := srcRow + sx*4
			di := dstRow + x*4
			dst.Pix[di] = src.Pix[si]
			dst.Pix[di+1] = src.Pix[si+1]
			dst.Pix[di+2] = src.Pix[si+2]
			dst.Pix[di+3] = 255
		}
	}
	return dst
}

// 3x5 crisp bitmap digit glyphs for coordinate labels on grid overlay
var digitFont = map[rune][5]string{
	'0': {"111", "101", "101", "101", "111"},
	'1': {"010", "110", "010", "010", "111"},
	'2': {"111", "001", "111", "100", "111"},
	'3': {"111", "001", "111", "001", "111"},
	'4': {"101", "101", "111", "001", "001"},
	'5': {"111", "100", "111", "001", "111"},
	'6': {"111", "100", "111", "101", "111"},
	'7': {"111", "001", "001", "010", "010"},
	'8': {"111", "101", "111", "101", "111"},
	'9': {"111", "101", "111", "001", "111"},
	',': {"000", "000", "000", "010", "100"},
}

func blendPixel(img *image.RGBA, x, y int, c color.RGBA, alpha float64) {
	b := img.Bounds()
	if x < b.Min.X || x >= b.Max.X || y < b.Min.Y || y >= b.Max.Y {
		return
	}
	i := (y-b.Min.Y)*img.Stride + (x-b.Min.X)*4
	inv := 1.0 - alpha
	img.Pix[i] = uint8(float64(img.Pix[i])*inv + float64(c.R)*alpha)
	img.Pix[i+1] = uint8(float64(img.Pix[i+1])*inv + float64(c.G)*alpha)
	img.Pix[i+2] = uint8(float64(img.Pix[i+2])*inv + float64(c.B)*alpha)
}

func drawLabelBadge(img *image.RGBA, px, py int, text string) {
	scale := 2
	charW := 4 * scale
	padX, padY := 3, 2
	bw := len(text)*charW + padX*2
	bh := 5*scale + padY*2
	bg := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	fg := color.RGBA{R: 255, G: 235, B: 110, A: 255}
	for dy := 0; dy < bh; dy++ {
		for dx := 0; dx < bw; dx++ {
			blendPixel(img, px+dx, py+dy, bg, 0.78)
		}
	}
	cx := px + padX
	for _, ch := range text {
		g, ok := digitFont[ch]
		if ok {
			for row := 0; row < 5; row++ {
				for col := 0; col < 3; col++ {
					if g[row][col] == '1' {
						for sy := 0; sy < scale; sy++ {
							for sx := 0; sx < scale; sx++ {
								blendPixel(img, cx+col*scale+sx, py+padY+row*scale+sy, fg, 1.0)
							}
						}
					}
				}
			}
		}
		cx += charW
	}
}

func overlayCoordinateGrid(img *image.RGBA, originX, originY, origW, origH int) {
	b := img.Bounds()
	dw, dh := b.Dx(), b.Dy()
	step := 200
	if origW <= 900 {
		step = 100
	}
	lineCol := color.RGBA{R: 255, G: 64, B: 129, A: 255}

	startX := ((originX + step - 1) / step) * step
	for sx := startX; sx < originX+origW; sx += step {
		dx := ((sx - originX) * dw) / origW
		for y := 0; y < dh; y++ {
			if y%4 < 2 {
				blendPixel(img, dx, y, lineCol, 0.42)
			}
		}
		drawLabelBadge(img, dx+3, 4, strconv.Itoa(sx))
	}

	startY := ((originY + step - 1) / step) * step
	for sy := startY; sy < originY+origH; sy += step {
		dy := ((sy - originY) * dh) / origH
		for x := 0; x < dw; x++ {
			if x%4 < 2 {
				blendPixel(img, x, dy, lineCol, 0.42)
			}
		}
		drawLabelBadge(img, 4, dy+3, strconv.Itoa(sy))
	}
}

func captureScreenPNG(x, y, w, h int, withGrid bool, maxWidth int) ([]byte, int, int, int, int, error) {
	rgba, cw, ch, sw, sh, err := captureScreenRGBA(x, y, w, h)
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	scaled := downscaleRGBA(rgba, maxWidth)
	if withGrid {
		overlayCoordinateGrid(scaled, x, y, cw, ch)
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, scaled); err != nil {
		return nil, 0, 0, 0, 0, err
	}
	return buf.Bytes(), cw, ch, sw, sh, nil
}

type desktopOCRLine struct {
	Text string `json:"text"`
	CX   int    `json:"cx"`
	CY   int    `json:"cy"`
}

func (b *Bundle) handleDesktopScreenshot(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	if targetHWND := uintptr(intArg(args, "hwnd", 0)); targetHWND != 0 {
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
		img, _, err := sandbox.CaptureWindowRGBA(targetHWND)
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
		return b.buildWindowCaptureResult(ctx, buf.Bytes(), origW, origH, savePath, publishPreview, includeOCR, "window_printwindow", targetHWND)
	}

	x := intArg(args, "x", 0)
	y := intArg(args, "y", 0)
	w := intArg(args, "width", 0)
	h := intArg(args, "height", 0)
	grid := boolArg(args, "grid", true)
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

	pngBytes, cw, ch, sw, sh, err := captureScreenPNG(x, y, w, h, grid, maxW)
	if err != nil {
		return nil, err
	}

	payload := map[string]any{
		"ok":         true,
		"region":     fmt.Sprintf("(%d,%d) %dx%d", x, y, cw, ch),
		"screen":     fmt.Sprintf("%dx%d", sw, sh),
		"png_bytes":  len(pngBytes),
		"grid":       grid,
		"coord_note": "Grid numbers and OCR (cx, cy) are TRUE native screen pixels — pass directly to desktop_input.",
	}

	if savePath != "" {
		if err := os.WriteFile(savePath, pngBytes, 0o644); err != nil {
			return nil, err
		}
		payload["saved_path"] = savePath
		if publishPreview && b.media != nil {
			if item, err := b.media.Register(savePath, filepath.Base(savePath), cw, ch, ""); err == nil {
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
	}

	if includeOCR {
		ocrScope := "full_screen"
		if x != 0 || y != 0 || w > 0 || h > 0 {
			ocrScope = "region"
		}
		if ocrLines, _, _, oErr := b.runDesktopOCR(ctx, "", x, y, cw, ch); oErr == nil {
			if len(ocrLines) > 80 {
				ocrLines = ocrLines[:80]
			}
			payload["ocr_scope"] = ocrScope
			payload["ocr_count"] = len(ocrLines)
			payload["ocr_lines"] = ocrLines
		}
	}

	cfg := b.cfgMgr.Get()
	if strings.TrimSpace(cfg.VisionAPIKey) != "" || strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" {
	outBytes, outMIME := media.CompressImageBytes(pngBytes, "image/png")
	outB64 := base64.StdEncoding.EncodeToString(outBytes)
	if rev, err := media.ReviewWithVisionAPI(ctx, cfg.VisionAPIKey, cfg.VisionModel, "image", outB64, outMIME); rev != "" {
			payload["ai_vision_review"] = rev
		} else if err != nil {
			payload["ai_vision_error"] = err.Error()
		}
	}

	rawJSON, _ := json.MarshalIndent(payload, "", "  ")
	outBytes, outMIME := media.CompressImageBytes(pngBytes, "image/png")
	return &mcp.ToolResult{
		Content: []mcp.ContentItem{
			{Type: "text", Text: string(rawJSON)},
			{Type: "image", Data: base64.StdEncoding.EncodeToString(outBytes), MimeType: outMIME},
		},
	}, nil
}

func (b *Bundle) runDesktopOCR(ctx context.Context, query string, cropX, cropY, cropW, cropH int) ([]desktopOCRLine, int, int, error) {
	// OCR runs on native-res ungridded capture (strictly cropped when region is provided) for maximum accuracy & speed
	pngBytes, w, h, _, _, err := captureScreenPNG(cropX, cropY, cropW, cropH, false, 0)
	if err != nil {
		return nil, 0, 0, err
	}
	tmpPNG := filepath.Join(b.cfgMgr.DataDir(), fmt.Sprintf("ocr-%d-%d.png", time.Now().UnixNano(), nextUniqueSeq()))
	if err := writeFileDirect(tmpPNG, pngBytes); err != nil {
		return nil, 0, 0, err
	}
	defer removeFileDirect(tmpPNG)

	ps := fmt.Sprintf(`
$ProgressPreference = 'SilentlyContinue'
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$asTaskGeneric = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`+"`"+`1' })[0]
function Await($op, $t) { $asTaskGeneric.MakeGenericMethod($t).Invoke($null, @($op)).GetAwaiter().GetResult() }
$null = [Windows.Storage.StorageFile, Windows.Storage, ContentType=WindowsRuntime]
$null = [Windows.Graphics.Imaging.BitmapDecoder, Windows.Graphics.Imaging, ContentType=WindowsRuntime]
$null = [Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType=WindowsRuntime]
$file = Await ([Windows.Storage.StorageFile]::GetFileFromPathAsync('%s')) ([Windows.Storage.StorageFile])
$stream = Await ($file.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream])
$decoder = Await ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($stream)) ([Windows.Graphics.Imaging.BitmapDecoder])
$bmp = Await ($decoder.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap])
$engine = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages()
$res = Await ($engine.RecognizeAsync($bmp)) ([Windows.Media.Ocr.OcrResult])
$items = New-Object System.Collections.ArrayList
foreach ($line in $res.Lines) {
  $minX = 99999; $minY = 99999; $maxX = 0; $maxY = 0
  foreach ($word in $line.Words) {
    $r = $word.BoundingRect
    if ($r.X -lt $minX) { $minX = $r.X }
    if ($r.Y -lt $minY) { $minY = $r.Y }
    if (($r.X + $r.Width) -gt $maxX) { $maxX = $r.X + $r.Width }
    if (($r.Y + $r.Height) -gt $maxY) { $maxY = $r.Y + $r.Height }
  }
  if ($maxX -gt $minX) {
    $null = $items.Add([pscustomobject]@{ text = $line.Text; cx = [int](($minX+$maxX)/2); cy = [int](($minY+$maxY)/2) })
  }
}
$stream.Dispose()
if ($items.Count -eq 0) { '[]' } else { ConvertTo-Json -InputObject @($items) -Compress }
`, strings.ReplaceAll(tmpPNG, "'", "''"))

	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encodePSUTF16LE(ps))
	hideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, w, h, fmt.Errorf("WinRT OCR failed: %w\n%s", err, strings.TrimSpace(stderr.String()))
	}

	rawJSON := strings.TrimSpace(strings.TrimPrefix(stdout.String(), "\xef\xbb\xbf"))
	lines := make([]desktopOCRLine, 0)
	if strings.HasPrefix(rawJSON, "[") {
		_ = json.Unmarshal([]byte(rawJSON), &lines)
	} else if strings.HasPrefix(rawJSON, "{") {
		var single desktopOCRLine
		if json.Unmarshal([]byte(rawJSON), &single) == nil && single.Text != "" {
			lines = append(lines, single)
		}
	}

	if cropX != 0 || cropY != 0 {
		for i := range lines {
			lines[i].CX += cropX
			lines[i].CY += cropY
		}
	}

	q := strings.ToLower(strings.TrimSpace(query))
	qCompact := strings.ReplaceAll(q, " ", "")
	if q != "" {
		filtered := make([]desktopOCRLine, 0)
		for _, l := range lines {
			low := strings.ToLower(l.Text)
			lowCompact := strings.ReplaceAll(low, " ", "")
			if strings.Contains(low, q) || (qCompact != "" && strings.Contains(lowCompact, qCompact)) {
				filtered = append(filtered, l)
			}
		}
		lines = filtered
	}
	if len(lines) > 200 {
		lines = lines[:200]
	}
	return lines, w, h, nil
}

func (b *Bundle) handleDesktopOCR(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	query := strArg(args, "query", "")
	x := intArg(args, "x", 0)
	y := intArg(args, "y", 0)
	w := intArg(args, "width", 0)
	h := intArg(args, "height", 0)
	lines, cw, ch, err := b.runDesktopOCR(ctx, query, x, y, w, h)
	if err != nil {
		return nil, err
	}
	scope := "full_screen"
	if x != 0 || y != 0 || w > 0 || h > 0 {
		scope = "region"
	}
	return mcp.JSONResult(map[string]any{
		"ok":        true,
		"ocr_scope": scope,
		"origin":    [2]int{x, y},
		"width":     cw,
		"height":    ch,
		"count":     len(lines),
		"lines":     lines,
	}), nil
}

func sendMouseEvent(flags uint32, mouseData uint32) {
	var in inputUnion
	in.Type = 0 // INPUT_MOUSE
	mi := (*mouseInput)(unsafe.Pointer(&in.Data[0]))
	mi.DwFlags = flags
	mi.MouseData = mouseData
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendKeyVK(vk uint16, up bool) {
	var in inputUnion
	in.Type = 1 // INPUT_KEYBOARD
	ki := (*keybdInput)(unsafe.Pointer(&in.Data[0]))
	ki.WVk = vk
	if up {
		ki.DwFlags = 0x0002
	}
	_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
}

func sendUnicodeChar(ch uint16) {
	var ins [2]inputUnion
	ins[0].Type = 1
	k0 := (*keybdInput)(unsafe.Pointer(&ins[0].Data[0]))
	k0.WScan = ch
	k0.DwFlags = 0x0004

	ins[1].Type = 1
	k1 := (*keybdInput)(unsafe.Pointer(&ins[1].Data[0]))
	k1.WScan = ch
	k1.DwFlags = 0x0004 | 0x0002

	_, _, _ = procSendInput.Call(2, uintptr(unsafe.Pointer(&ins[0])), unsafe.Sizeof(ins[0]))
}

func lookupVK(name string) (uint16, bool) {
	n := strings.ToLower(strings.TrimSpace(name))
	if len(n) == 1 {
		c := n[0]
		if c >= 'a' && c <= 'z' {
			return uint16(c - 'a' + 'A'), true
		}
		if c >= '0' && c <= '9' {
			return uint16(c), true
		}
	}
	table := map[string]uint16{
		"ctrl": 0x11, "control": 0x11, "shift": 0x10, "alt": 0x12, "win": 0x5B,
		"enter": 0x0D, "return": 0x0D, "tab": 0x09, "esc": 0x1B, "escape": 0x1B,
		"space": 0x20, "backspace": 0x08, "delete": 0x2E, "del": 0x2E,
		"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
		"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
		"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75,
		"f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7A, "f12": 0x7B,
	}
	vk, ok := table[n]
	return vk, ok
}

func executeSingleDesktopAction(args map[string]any) (map[string]any, error) {
	action := strings.ToLower(strArg(args, "action", ""))
	x := intArg(args, "x", -1)
	y := intArg(args, "y", -1)

	switch action {
	case "sleep":
		ms := intArg(args, "ms", 300)
		if ms < 0 {
			ms = 0
		}
		if ms > 10000 {
			ms = 10000
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return map[string]any{"ok": true, "action": "sleep", "ms": ms}, nil

	case "move":
		_, _, _ = procSetCursorPos.Call(uintptr(x), uintptr(y))
		return map[string]any{"ok": true, "action": "move", "x": x, "y": y}, nil

	case "drag":
		toX := intArg(args, "to_x", -1)
		toY := intArg(args, "to_y", -1)
		if x < 0 || y < 0 || toX < 0 || toY < 0 {
			return nil, errors.New("drag requires x, y, to_x, to_y")
		}
		_, _, _ = procSetCursorPos.Call(uintptr(x), uintptr(y))
		time.Sleep(30 * time.Millisecond)
		sendMouseEvent(0x0002, 0) // LEFTDOWN
		const steps = 12
		for i := 1; i <= steps; i++ {
			cx := x + (toX-x)*i/steps
			cy := y + (toY-y)*i/steps
			_, _, _ = procSetCursorPos.Call(uintptr(cx), uintptr(cy))
			time.Sleep(15 * time.Millisecond)
		}
		sendMouseEvent(0x0004, 0) // LEFTUP
		return map[string]any{"ok": true, "action": "drag", "from": [2]int{x, y}, "to": [2]int{toX, toY}}, nil

	case "click", "double_click", "right_click":
		if x >= 0 && y >= 0 {
			_, _, _ = procSetCursorPos.Call(uintptr(x), uintptr(y))
			time.Sleep(25 * time.Millisecond)
		}
		switch action {
		case "click":
			sendMouseEvent(0x0002, 0)
			sendMouseEvent(0x0004, 0)
		case "double_click":
			sendMouseEvent(0x0002, 0)
			sendMouseEvent(0x0004, 0)
			time.Sleep(55 * time.Millisecond)
			sendMouseEvent(0x0002, 0)
			sendMouseEvent(0x0004, 0)
		case "right_click":
			sendMouseEvent(0x0008, 0)
			sendMouseEvent(0x0010, 0)
		}
		return map[string]any{"ok": true, "action": action, "x": x, "y": y}, nil

	case "scroll":
		if x >= 0 && y >= 0 {
			_, _, _ = procSetCursorPos.Call(uintptr(x), uintptr(y))
		}
		delta := intArg(args, "delta", -3) * 120
		sendMouseEvent(0x0800, uint32(int32(delta)))
		return map[string]any{"ok": true, "action": "scroll", "delta": delta}, nil

	case "type_text":
		text := strArg(args, "text", "")
		for _, r := range text {
			if r == '\n' {
				sendKeyVK(0x0D, false)
				sendKeyVK(0x0D, true)
				continue
			}
			sendUnicodeChar(uint16(r))
		}
		return map[string]any{"ok": true, "action": "type_text", "chars": len([]rune(text))}, nil

	case "hotkey":
		keys := strArg(args, "keys", "")
		parts := strings.Split(keys, "+")
		var vks []uint16
		for _, p := range parts {
			vk, ok := lookupVK(p)
			if !ok {
				return nil, fmt.Errorf("unknown key in hotkey: %q", p)
			}
			vks = append(vks, vk)
		}
		for _, vk := range vks {
			sendKeyVK(vk, false)
		}
		time.Sleep(35 * time.Millisecond)
		for i := len(vks) - 1; i >= 0; i-- {
			sendKeyVK(vks[i], true)
		}
		return map[string]any{"ok": true, "action": "hotkey", "keys": keys}, nil

	case "focus_window":
		hwnd := uintptr(intArg(args, "hwnd", 0))
		if hwnd == 0 {
			return nil, errors.New("hwnd is required")
		}
		if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
			_, _, _ = procShowWindow.Call(hwnd, 9) // SW_RESTORE only if minimized
		}
		fgBefore, _, _ := procGetForegroundWindow.Call()
		curTid, _, _ := procGetCurrentThreadId.Call()
		var fgPid, targetPid uint32
		fgTid, _, _ := procGetWindowThreadProcessId.Call(fgBefore, uintptr(unsafe.Pointer(&fgPid)))
		targetTid, _, _ := procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&targetPid)))

		attachedFG := false
		if fgTid != 0 && fgTid != curTid {
			if r, _, _ := procAttachThreadInput.Call(curTid, fgTid, 1); r != 0 {
				attachedFG = true
			}
		}
		attachedTarget := false
		if targetTid != 0 && targetTid != curTid && targetTid != fgTid {
			if r, _, _ := procAttachThreadInput.Call(curTid, targetTid, 1); r != 0 {
				attachedTarget = true
			}
		}
		_, _, _ = procBringWindowToTop.Call(hwnd)
		_, _, _ = procSetForegroundWindow.Call(hwnd)
		if attachedTarget {
			_, _, _ = procAttachThreadInput.Call(curTid, targetTid, 0)
		}
		if attachedFG {
			_, _, _ = procAttachThreadInput.Call(curTid, fgTid, 0)
		}
		time.Sleep(80 * time.Millisecond)

		fgAfter, _, _ := procGetForegroundWindow.Call()
		focused := fgAfter == hwnd
		fgTitle, fgProc, _ := getWindowTitleAndProc(fgAfter)
		res := map[string]any{
			"ok":                 focused,
			"focused":            focused,
			"action":             "focus_window",
			"hwnd":               hwnd,
			"foreground_hwnd":    fgAfter,
			"foreground_title":   fgTitle,
			"foreground_process": fgProc,
		}
		if !focused {
			res["warning"] = fmt.Sprintf("Failed to acquire foreground focus (still owned by %q / %s, hwnd=%d — possibly a fullscreen/elevated window)", fgTitle, fgProc, fgAfter)
		}
		return res, nil

	default:
		return nil, fmt.Errorf("unknown desktop_input action: %s", action)
	}
}

func (b *Bundle) handleDesktopInput(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	cfg := b.cfgMgr.Get()
	if cfg.ReadOnlyMode {
		return nil, errors.New("desktop_input disabled in readOnlyMode")
	}
	if !cfg.AllowForegroundInput {
		return nil, errors.New("desktop_input is locked by Zero-Interference Foreground Protection (allowForegroundInput=false) so your user's physical mouse, keyboard, and fullscreen apps are never disturbed. Use browser_control (headless/sandbox), sandbox_desktop (OS-isolated hidden desktop), or window_control(hwnd=...) (zero-focus UIA + PrintWindow) instead! The user can unlock foreground input in http://127.0.0.1:28791 if explicitly needed.")
	}

	var summary any
	if rawSteps, ok := args["steps"].([]any); ok && len(rawSteps) > 0 {
		if len(rawSteps) > 20 {
			return nil, errors.New("maximum 20 steps per desktop_input macro")
		}
		abortOnFocusFail := boolArg(args, "abort_on_focus_fail", true)
		results := make([]map[string]any, 0, len(rawSteps))
		aborted := false
		failedStep := 0
		var abortReason string
		for i, item := range rawSteps {
			m, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("step[%d] must be an object", i)
			}
			res, err := executeSingleDesktopAction(m)
			if err != nil {
				return nil, fmt.Errorf("step[%d] failed: %w", i, err)
			}
			results = append(results, res)
			if abortOnFocusFail && res["action"] == "focus_window" && res["focused"] == false {
				aborted = true
				failedStep = i + 1
				abortReason = fmt.Sprint(res["warning"])
				break
			}
		}
		summary = map[string]any{
			"ok":            !aborted,
			"aborted":       aborted,
			"stepsExecuted": len(results),
			"stepsPlanned":  len(rawSteps),
			"results":       results,
		}
		if aborted {
			summary.(map[string]any)["failed_step"] = failedStep
			summary.(map[string]any)["reason"] = abortReason
		}
	} else {
		res, err := executeSingleDesktopAction(args)
		if err != nil {
			return nil, err
		}
		summary = res
	}

	textBytes, _ := json.MarshalIndent(summary, "", "  ")
	items := []mcp.ContentItem{{Type: "text", Text: string(textBytes)}}

	if boolArg(args, "screenshot_after", false) {
		time.Sleep(200 * time.Millisecond)
		if pngBytes, _, _, _, _, err := captureScreenPNG(0, 0, 0, 0, true, 1400); err == nil {
			outBytes, outMIME := media.CompressImageBytes(pngBytes, "image/png")
			items = append(items, mcp.ContentItem{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(outBytes),
				MimeType: outMIME,
			})
		}
	}
	return &mcp.ToolResult{Content: items}, nil
}

func (b *Bundle) handleDesktopClipboard(_ context.Context, args map[string]any) (*mcp.ToolResult, error) {
	action := strings.ToLower(strArg(args, "action", "get"))
	const cfUnicodeText = 13

	switch action {
	case "get":
		r, _, _ := procOpenClipboard.Call(0)
		if r == 0 {
			return nil, errors.New("OpenClipboard failed")
		}
		defer procCloseClipboard.Call()
		h, _, _ := procGetClipboardData.Call(cfUnicodeText)
		if h == 0 {
			return mcp.JSONResult(map[string]any{"ok": true, "text": ""}), nil
		}
		ptr, _, _ := procGlobalLock.Call(h)
		if ptr == 0 {
			return mcp.JSONResult(map[string]any{"ok": true, "text": ""}), nil
		}
		defer procGlobalUnlock.Call(h)
		nChars, _, _ := procLstrlenW.Call(ptr)
		if nChars == 0 {
			return mcp.JSONResult(map[string]any{"ok": true, "text": ""}), nil
		}
		if nChars > 1<<20 {
			nChars = 1 << 20
		}
		u16 := make([]uint16, nChars)
		_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u16[0])), ptr, nChars*2)
		return mcp.JSONResult(map[string]any{"ok": true, "text": syscall.UTF16ToString(u16)}), nil

	case "set":
		cfg := b.cfgMgr.Get()
		if cfg.ReadOnlyMode {
			return nil, errors.New("clipboard set disabled in readOnlyMode")
		}
		if !cfg.AllowForegroundInput {
			return nil, errors.New("desktop_clipboard(set) is locked by Zero-Interference Foreground Protection (allowForegroundInput=false) so the user's physical clipboard is never overwritten. Use sandbox_desktop(set_text) or window_control(set_text) instead.")
		}
		text := strArg(args, "text", "")
		u16, _ := syscall.UTF16FromString(text)
		size := uintptr(len(u16) * 2)
		const gmemMoveable = 0x0002
		hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
		if hMem == 0 {
			return nil, errors.New("GlobalAlloc failed")
		}
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			return nil, errors.New("GlobalLock failed")
		}
		_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), size)
		procGlobalUnlock.Call(hMem)

		r, _, _ := procOpenClipboard.Call(0)
		if r == 0 {
			return nil, errors.New("OpenClipboard failed")
		}
		defer procCloseClipboard.Call()
		_, _, _ = procEmptyClipboard.Call()
		_, _, _ = procSetClipboardData.Call(cfUnicodeText, hMem)
		return mcp.JSONResult(map[string]any{"ok": true, "chars": len([]rune(text))}), nil

	default:
		return nil, fmt.Errorf("unknown desktop_clipboard action: %s", action)
	}
}
