//go:build windows

package quickchat

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32DLL                  = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow    = user32DLL.NewProc("GetForegroundWindow")
	procGetWindowTextLengthW   = user32DLL.NewProc("GetWindowTextLengthW")
	procGetWindowTextW         = user32DLL.NewProc("GetWindowTextW")
	procGetWindowThreadProcID  = user32DLL.NewProc("GetWindowThreadProcessId")
	procSetForegroundWindow    = user32DLL.NewProc("SetForegroundWindow")
)

var friendlyWindowsAppNames = map[string]string{
	"msedge":          "Microsoft Edge",
	"chrome":          "Google Chrome",
	"firefox":         "Firefox",
	"brave":           "Brave",
	"opera":           "Opera",
	"vivaldi":         "Vivaldi",
	"code":            "Visual Studio Code",
	"cursor":          "Cursor",
	"explorer":        "File Explorer",
	"windowsterminal": "Windows Terminal",
	"powershell":      "PowerShell",
	"pwsh":            "PowerShell",
	"cmd":             "Command Prompt",
	"notepad":         "Notepad",
	"wechat":          "WeChat",
	"slack":           "Slack",
	"discord":         "Discord",
	"notion":          "Notion",
	"obsidian":        "Obsidian",
	"winword":         "Microsoft Word",
	"excel":           "Microsoft Excel",
	"powerpnt":        "Microsoft PowerPoint",
	"outlook":         "Microsoft Outlook",
}

// NewNativeProber creates the zero-CGO Windows active window prober.
func NewNativeProber() Prober {
	return nativeWindowsProber{}
}

type nativeWindowsProber struct{}

func (nativeWindowsProber) CheckAccessibility() AccessibilityStatus {
	// Windows does not gate foreground window reading behind a macOS-style Accessibility TCC toggle.
	return AccessibilityStatus{Supported: false, Granted: true}
}

func (nativeWindowsProber) OpenAccessibilitySettings() error {
	return nil
}

func (nativeWindowsProber) RestoreForegroundWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	_, _, _ = procSetForegroundWindow.Call(hwnd)
}

func (p nativeWindowsProber) ProbeFrontmost(ctx context.Context) FrontContext {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return FrontContext{}
	}
	ch := make(chan FrontContext, 1)
	go func() {
		ch <- p.probeSync()
	}()
	select {
	case fc := <-ch:
		return fc
	case <-ctx.Done():
		return FrontContext{}
	}
}

func (nativeWindowsProber) probeSync() FrontContext {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return FrontContext{AccessibilityGranted: true}
	}

	var pid uint32
	_, _, _ = procGetWindowThreadProcID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))

	title := readWindowTitleW(hwnd)
	exeBase := readProcessExeBase(pid)
	appName := friendlyAppNameFromExe(exeBase)

	fc := FrontContext{
		AppName:              appName,
		BundleID:             exeBase,
		PID:                  int32(pid),
		WindowID:             uint64(hwnd),
		WindowTitle:          title,
		PrevHWND:             hwnd,
		AccessibilityGranted: true,
	}
	return SanitizeFrontContext(fc)
}

func readWindowTitleW(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if n == 0 || n > 4096 {
		return ""
	}
	buf := make([]uint16, n+1)
	got, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if got == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:got])
}

func readProcessExeBase(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, windows.MAX_PATH*2)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	// Immediately drop the full host filesystem path; retain basename only.
	fullPath := syscall.UTF16ToString(buf[:size])
	return filepath.Base(fullPath)
}

func friendlyAppNameFromExe(exeBase string) string {
	base := strings.TrimSpace(exeBase)
	if base == "" {
		return ""
	}
	noExt := strings.TrimSuffix(base, filepath.Ext(base))
	if friendly, ok := friendlyWindowsAppNames[strings.ToLower(noExt)]; ok {
		return friendly
	}
	return noExt
}
