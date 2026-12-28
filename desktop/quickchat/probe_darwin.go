//go:build darwin

package quickchat

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo/plugins/permissionflow"
)

const (
	appKitPath              = "/System/Library/Frameworks/AppKit.framework/AppKit"
	applicationServicesPath = "/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices"
	coreFoundationPath      = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	coreGraphicsPath        = "/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics"
	libObjCPath             = "/usr/lib/libobjc.A.dylib"

	cgWindowListOptionOnScreenOnly        uint32 = 1 << 0
	cgWindowListExcludeDesktopElements    uint32 = 1 << 4
	kCGNullWindowID                       uint32 = 0
	axErrorSuccess                        int32  = 0
	axMessagingTimeoutSeconds             float32 = 0.04
)

var (
	darwinOnce sync.Once
	darwinErr  error

	axCreateApplication     func(pid int32) uintptr
	axCopyAttributeValue    func(elem uintptr, attr objc.ID, value *uintptr) int32
	axSetMessagingTimeout   func(elem uintptr, timeout float32) int32
	cgWindowListCopyInfo    func(option, relativeTo uint32) objc.ID
	cfRelease               func(ref uintptr)
	cfGetTypeID             func(ref uintptr) uintptr
	cfStringGetTypeID       func() uintptr

	sendInt32  func(obj objc.ID, s objc.SEL) int32
	sendInt64  func(obj objc.ID, s objc.SEL) int64
	sendUint64 func(obj objc.ID, s objc.SEL) uint64
	sendUint   func(obj objc.ID, s objc.SEL) uint
	sendString func(obj objc.ID, s objc.SEL) string

	poolPush uintptr
	poolPop  uintptr
)

var browserBundlePrefixes = []string{
	"com.apple.safari",
	"com.google.chrome",
	"com.brave.browser",
	"com.microsoft.edgemac",
	"company.thebrowser.browser", // Arc
	"company.thebrowser.dia",     // Dia
	"org.mozilla.firefox",
	"com.vivaldi.vivaldi",
	"com.operasoftware.opera",
	"com.kagi.kagimacos", // Orion
	"app.zen-browser.zen",
}

func loadDarwinProbe() error {
	darwinOnce.Do(func() {
		libs := make(map[string]uintptr, 5)
		for _, p := range []string{appKitPath, applicationServicesPath, coreFoundationPath, coreGraphicsPath, libObjCPath} {
			h, err := purego.Dlopen(p, purego.RTLD_LAZY|purego.RTLD_GLOBAL)
			if err != nil {
				darwinErr = fmt.Errorf("quickchat darwin dlopen %s: %w", p, err)
				return
			}
			libs[p] = h
		}
		for _, sym := range []struct {
			fn        any
			lib, name string
		}{
			{&axCreateApplication, applicationServicesPath, "AXUIElementCreateApplication"},
			{&axCopyAttributeValue, applicationServicesPath, "AXUIElementCopyAttributeValue"},
			{&axSetMessagingTimeout, applicationServicesPath, "AXUIElementSetMessagingTimeout"},
			{&cgWindowListCopyInfo, coreGraphicsPath, "CGWindowListCopyWindowInfo"},
			{&cfRelease, coreFoundationPath, "CFRelease"},
			{&cfGetTypeID, coreFoundationPath, "CFGetTypeID"},
			{&cfStringGetTypeID, coreFoundationPath, "CFStringGetTypeID"},
		} {
			ptr, err := purego.Dlsym(libs[sym.lib], sym.name)
			if err != nil {
				darwinErr = fmt.Errorf("quickchat darwin dlsym %s: %w", sym.name, err)
				return
			}
			purego.RegisterFunc(sym.fn, ptr)
		}
		msgSend, err := purego.Dlsym(libs[libObjCPath], "objc_msgSend")
		if err != nil {
			darwinErr = fmt.Errorf("quickchat darwin dlsym objc_msgSend: %w", err)
			return
		}
		purego.RegisterFunc(&sendInt32, msgSend)
		purego.RegisterFunc(&sendInt64, msgSend)
		purego.RegisterFunc(&sendUint64, msgSend)
		purego.RegisterFunc(&sendUint, msgSend)
		purego.RegisterFunc(&sendString, msgSend)
		poolPush, _ = purego.Dlsym(libs[libObjCPath], "objc_autoreleasePoolPush")
		poolPop, _ = purego.Dlsym(libs[libObjCPath], "objc_autoreleasePoolPop")
	})
	return darwinErr
}

func darwinSel(name string) objc.SEL { return objc.RegisterName(name) }
func darwinClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func withAutoreleasePool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if poolPush != 0 && poolPop != 0 {
		p, _, _ := purego.SyscallN(poolPush)
		defer purego.SyscallN(poolPop, p)
	}
	fn()
}

func nsString(s string) objc.ID {
	b := append([]byte(s), 0)
	return darwinClass("NSString").Send(darwinSel("stringWithUTF8String:"), &b[0])
}

func nsStringToGo(id objc.ID) string {
	if id == 0 {
		return ""
	}
	return sendString(id, darwinSel("UTF8String"))
}

// NewNativeProber creates the zero-CGO macOS active window prober.
func NewNativeProber() Prober {
	return nativeDarwinProber{}
}

type nativeDarwinProber struct{}

func (nativeDarwinProber) CheckAccessibility() AccessibilityStatus {
	st, err := permissionflow.Check(permissionflow.Accessibility)
	if err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			return AccessibilityStatus{Supported: false, Granted: true}
		}
		return AccessibilityStatus{Supported: true, Granted: false}
	}
	return AccessibilityStatus{
		Supported: true,
		Granted:   st == permissionflow.Granted,
	}
}

func (nativeDarwinProber) OpenAccessibilitySettings() error {
	return permissionflow.OpenSettings(permissionflow.Accessibility)
}

func (nativeDarwinProber) RestoreForegroundWindow(_ uintptr) {
	// macOS NSPanel (WindowOptions.Panel) returns focus to the previous app automatically.
}

func (p nativeDarwinProber) ProbeFrontmost(ctx context.Context) FrontContext {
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

func (p nativeDarwinProber) probeSync() FrontContext {
	acc := p.CheckAccessibility()
	if err := loadDarwinProbe(); err != nil {
		return FrontContext{AccessibilityGranted: acc.Granted}
	}

	var fc FrontContext
	fc.AccessibilityGranted = acc.Granted

	withAutoreleasePool(func() {
		ws := darwinClass("NSWorkspace").Send(darwinSel("sharedWorkspace"))
		if ws == 0 {
			return
		}
		frontApp := ws.Send(darwinSel("frontmostApplication"))
		if frontApp == 0 {
			return
		}
		// Never read bundleURL / executableURL; only read localizedName, bundleIdentifier, PID.
		fc.AppName = nsStringToGo(frontApp.Send(darwinSel("localizedName")))
		fc.BundleID = nsStringToGo(frontApp.Send(darwinSel("bundleIdentifier")))
		fc.PID = sendInt32(frontApp, darwinSel("processIdentifier"))

		if IsBlockedAppOrWindow(fc.AppName, fc.BundleID, "") {
			fc = FrontContext{Blocked: true, AccessibilityGranted: acc.Granted}
			return
		}

		if fc.PID > 0 {
			fc.WindowID = findTopWindowIDForPID(fc.PID)
		}

		// Silent degradation: never call AX APIs or trigger system TCC dialogs when ungranted.
		if !acc.Granted || fc.PID <= 0 {
			return
		}

		appElem := axCreateApplication(fc.PID)
		if appElem == 0 {
			return
		}
		defer cfRelease(appElem)
		_ = axSetMessagingTimeout(appElem, axMessagingTimeoutSeconds)

		// Focused window title
		var winRef uintptr
		if axCopyAttributeValue(appElem, nsString("AXFocusedWindow"), &winRef) == axErrorSuccess && winRef != 0 {
			defer cfRelease(winRef)
			fc.WindowTitle = copyAXStringAttr(winRef, "AXTitle")
			if IsBlockedAppOrWindow(fc.AppName, fc.BundleID, fc.WindowTitle) {
				fc = FrontContext{Blocked: true, AccessibilityGranted: acc.Granted}
				return
			}
			if isBrowserBundle(fc.BundleID) {
				if u := copyAXStringAttr(winRef, "AXDocument"); u != "" {
					fc.BrowserURL = u
				} else if u := copyAXStringAttr(winRef, "AXURL"); u != "" {
					fc.BrowserURL = u
				}
			}
		}

		// Focused UI element selected text (skip secure password fields strictly)
		var focusedRef uintptr
		if axCopyAttributeValue(appElem, nsString("AXFocusedUIElement"), &focusedRef) == axErrorSuccess && focusedRef != 0 {
			defer cfRelease(focusedRef)
			role := copyAXStringAttr(focusedRef, "AXRole")
			subrole := copyAXStringAttr(focusedRef, "AXSubrole")
			if role != "AXSecureTextField" && subrole != "AXSecureTextField" {
				fc.SelectedText = copyAXStringAttr(focusedRef, "AXSelectedText")
			}
		}
	})

	return SanitizeFrontContext(fc)
}

func copyAXStringAttr(elem uintptr, attrName string) string {
	var val uintptr
	if axCopyAttributeValue(elem, nsString(attrName), &val) != axErrorSuccess || val == 0 {
		return ""
	}
	defer cfRelease(val)
	if cfGetTypeID(val) != cfStringGetTypeID() {
		// Handle NSURL (e.g. AXURL attribute) via absoluteString if applicable.
		obj := objc.ID(val)
		if obj != 0 && objc.Send[bool](obj, darwinSel("respondsToSelector:"), darwinSel("absoluteString")) {
			abs := obj.Send(darwinSel("absoluteString"))
			return nsStringToGo(abs)
		}
		return ""
	}
	return nsStringToGo(objc.ID(val))
}

func findTopWindowIDForPID(pid int32) uint64 {
	if cgWindowListCopyInfo == nil {
		return 0
	}
	arr := cgWindowListCopyInfo(cgWindowListOptionOnScreenOnly|cgWindowListExcludeDesktopElements, kCGNullWindowID)
	if arr == 0 {
		return 0
	}
	defer cfRelease(uintptr(arr))

	count := sendUint(arr, darwinSel("count"))
	kOwnerPID := nsString("kCGWindowOwnerPID")
	kLayer := nsString("kCGWindowLayer")
	kNumber := nsString("kCGWindowNumber")

	for i := uint(0); i < count; i++ {
		dict := arr.Send(darwinSel("objectAtIndex:"), i)
		if dict == 0 {
			continue
		}
		ownerObj := dict.Send(darwinSel("objectForKey:"), kOwnerPID)
		if ownerObj == 0 || sendInt32(ownerObj, darwinSel("intValue")) != pid {
			continue
		}
		layerObj := dict.Send(darwinSel("objectForKey:"), kLayer)
		if layerObj != 0 && sendInt64(layerObj, darwinSel("integerValue")) != 0 {
			continue
		}
		numObj := dict.Send(darwinSel("objectForKey:"), kNumber)
		if numObj != 0 {
			if id := sendUint64(numObj, darwinSel("unsignedLongLongValue")); id != 0 {
				return id
			}
		}
	}
	return 0
}

func isBrowserBundle(bundleID string) bool {
	b := strings.ToLower(strings.TrimSpace(bundleID))
	if b == "" {
		return false
	}
	for _, p := range browserBundlePrefixes {
		if strings.HasPrefix(b, p) {
			return true
		}
	}
	return false
}

// Keep unsafe referenced so go vet/compiler stay satisfied if helper signatures evolve.
var _ = unsafe.Pointer(nil)
