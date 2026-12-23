//go:build windows

package tray

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

//go:embed gemini-chan.ico
var trayIcoBytes []byte

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procLoadImageW          = user32.NewProc("LoadImageW")
	procDestroyIcon         = user32.NewProc("DestroyIcon")
	procCreatePopupMenu     = user32.NewProc("CreatePopupMenu")
	procAppendMenuW         = user32.NewProc("AppendMenuW")
	procTrackPopupMenu      = user32.NewProc("TrackPopupMenu")
	procDestroyMenu         = user32.NewProc("DestroyMenu")
	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procShellNotifyIconW    = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy       = 0x0002
	wmCommand       = 0x0111
	wmUser          = 0x0400
	wmTrayCallback  = wmUser + 1
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo    = 0x00000001
	niifWarning = 0x00000002
	niifError   = 0x00000003

	imageIcon      = 1
	lrLoadFromFile = 0x0010

	mfString    = 0x00000000
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	cmdOpenUI       = 1001
	cmdToggleRO     = 1002
	cmdOpenLog      = 1003
	cmdQuit         = 1004
	cmdOpenLive     = 1005
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type point struct {
	X, Y int32
}

type msgStruct struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type Callbacks struct {
	DataDir        string
	AdminURL       string
	LogFilePath    string
	IsReadOnly     func() bool
	ToggleReadOnly func()
	OnQuit         func()
}

type Tray struct {
	cb   Callbacks
	mu   sync.Mutex
	hwnd uintptr
	nid  notifyIconDataW
}

var (
	activeTrayMu sync.Mutex
	activeTray   *Tray
)

func Start(cb Callbacks) *Tray {
	t := &Tray{cb: cb}
	go t.runLoop()
	return t
}

func (t *Tray) UpdateTooltip(text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hwnd == 0 {
		return
	}
	copyUTF16(t.nid.SzTip[:], text)
	t.nid.UFlags = nifTip
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&t.nid)))
}

// ShowBalloon displays a Windows NIF_INFO balloon / toast notification from the active tray icon.
func ShowBalloon(title, message string, flags uint32) {
	activeTrayMu.Lock()
	t := activeTray
	activeTrayMu.Unlock()
	if t == nil {
		return
	}
	t.ShowBalloon(title, message, flags)
}

func (t *Tray) ShowBalloon(title, message string, flags uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hwnd == 0 {
		return
	}
	copyUTF16(t.nid.SzInfoTitle[:], title)
	copyUTF16(t.nid.SzInfo[:], message)
	t.nid.DwInfoFlags = flags
	t.nid.UFlags = nifInfo
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&t.nid)))
}

func (t *Tray) Stop() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmDestroy, 0, 0)
	}
}

func copyUTF16(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u16) > len(dst) {
		u16 = u16[:len(dst)-1]
	}
	copy(dst, u16)
}

func openURL(u string) error {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// OpenAppWindow opens targetURL in a standalone Chrome/Edge app window (no address bar),
// reusing an existing window with the same title if already open, and falling back to
// the default browser if neither Chrome nor Edge is found.
func OpenAppWindow(targetURL string, width, height int) (reused bool, err error) {
	return openAppWindow(targetURL, width, height)
}

func openAppWindow(targetURL string, width, height int) (reused bool, err error) {
	titleHint := "Gemini 本地星枢"
	if strings.HasSuffix(targetURL, "/live") {
		titleHint = "实时监视"
	}
	if focusExistingAppWindow(titleHint) {
		return true, nil
	}
	candidates := []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		filepath.Join(os.Getenv("LOCALAPPDATA"), `Google\Chrome\Application\chrome.exe`),
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
	}
	winSize := fmt.Sprintf("--window-size=%d,%d", width, height)
	for _, bin := range candidates {
		if bin != "" {
			if _, statErr := os.Stat(bin); statErr == nil {
				cmd := exec.Command(bin, "--app="+targetURL, winSize)
				if startErr := cmd.Start(); startErr == nil {
					return false, nil
				} else {
					err = startErr
				}
			}
		}
	}
	if fallbackErr := openURL(targetURL); fallbackErr != nil {
		return false, fallbackErr
	}
	return false, nil
}

func focusExistingAppWindow(titleSubstr string) bool {
	if titleSubstr == "" {
		return false
	}
	user32 := syscall.NewLazyDLL("user32.dll")
	procEnumWindows := user32.NewProc("EnumWindows")
	procGetWindowTextW := user32.NewProc("GetWindowTextW")
	procIsWindowVisible := user32.NewProc("IsWindowVisible")
	procShowWindow := user32.NewProc("ShowWindow")
	procSetForegroundWindow := user32.NewProc("SetForegroundWindow")
	var found uintptr
	cb := syscall.NewCallback(func(hwnd, lparam uintptr) uintptr {
		v, _, _ := procIsWindowVisible.Call(hwnd)
		if v == 0 {
			return 1
		}
		buf := make([]uint16, 256)
		n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n > 0 {
			title := syscall.UTF16ToString(buf[:n])
			if strings.Contains(title, titleSubstr) {
				found = hwnd
				return 0
			}
		}
		return 1
	})
	_, _, _ = procEnumWindows.Call(cb, 0)
	if found != 0 {
		const swRestore = 9
		_, _, _ = procShowWindow.Call(found, swRestore)
		_, _, _ = procSetForegroundWindow.Call(found)
		return true
	}
	return false
}

func openFloatingMonitor(adminURL string) {
	_, _ = openAppWindow(adminURL+"/live", 1080, 760)
}

func (t *Tray) runLoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	activeTrayMu.Lock()
	activeTray = t
	activeTrayMu.Unlock()

	icoPath := filepath.Join(t.cb.DataDir, "gemini-chan-tray.ico")
	_ = os.WriteFile(icoPath, trayIcoBytes, 0o600)
	icoPathW, _ := syscall.UTF16PtrFromString(icoPath)
	hIcon, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(icoPathW)), imageIcon, 32, 32, lrLoadFromFile)
	if hIcon != 0 {
		defer procDestroyIcon.Call(hIcon)
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("GeminiChanMCPTrayClass")
	wndProc := syscall.NewCallback(trayWndProc)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   wndProc,
		HInstance:     hInst,
		LpszClassName: className,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(className)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return
	}

	t.mu.Lock()
	t.hwnd = hwnd
	t.nid = notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            hIcon,
	}
	copyUTF16(t.nid.SzTip[:], "Gemini 本地星枢 (左键打开控制台)")
	_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&t.nid)))
	t.mu.Unlock()

	var m msgStruct
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	t.mu.Lock()
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&t.nid)))
	t.hwnd = 0
	t.mu.Unlock()
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeTrayMu.Lock()
	t := activeTray
	activeTrayMu.Unlock()

	switch msg {
	case wmTrayCallback:
		switch uint32(lParam) {
		case wmLButtonUp, wmLButtonDblClk:
			if t != nil && t.cb.AdminURL != "" {
				openAppWindow(t.cb.AdminURL, 1180, 780)
			}
		case wmRButtonUp:
			if t != nil {
				t.showMenu(hwnd)
			}
		}
		return 0

	case wmCommand:
		if t != nil {
			switch uint32(wParam & 0xFFFF) {
			case cmdOpenUI:
				openAppWindow(t.cb.AdminURL, 1180, 780)
			case cmdOpenLive:
				openFloatingMonitor(t.cb.AdminURL)
			case cmdToggleRO:
				if t.cb.ToggleReadOnly != nil {
					t.cb.ToggleReadOnly()
				}
			case cmdOpenLog:
				if t.cb.LogFilePath != "" {
					openURL(t.cb.LogFilePath)
				}
			case cmdQuit:
				if t.cb.OnQuit != nil {
					go t.cb.OnQuit()
				}
				_, _, _ = procDestroyWindow.Call(hwnd)
			}
		}
		return 0

	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (t *Tray) showMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	addItem := func(flags uintptr, id uintptr, label string) {
		var lp uintptr
		if label != "" {
			p, _ := syscall.UTF16PtrFromString(label)
			lp = uintptr(unsafe.Pointer(p))
		}
		_, _, _ = procAppendMenuW.Call(menu, flags, id, lp)
	}

	roFlags := uintptr(mfString)
	roLabel := "开启只读守护模式"
	if t.cb.IsReadOnly != nil && t.cb.IsReadOnly() {
		roFlags |= mfChecked
		roLabel = "只读守护模式（已开启）"
	}

	addItem(mfString, cmdOpenLive, "打开后台监视小窗 (Computer Use 实时流)")
	addItem(mfString, cmdOpenUI, fmt.Sprintf("打开 Gemini 本地星枢 (%s)", t.cb.AdminURL))
	addItem(roFlags, cmdToggleRO, roLabel)
	addItem(mfString, cmdOpenLog, "查看运行日志 (mcp-hub.log)")
	addItem(mfSeparator, 0, "")
	addItem(mfString, cmdQuit, "退出 Gemini 本地星枢")

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	_, _, _ = procTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
}
