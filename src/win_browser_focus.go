//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	procEnumWindows                = user32.NewProc("EnumWindows")
	procIsWindowVisible            = user32.NewProc("IsWindowVisible")
	procIsIconic                   = user32.NewProc("IsIconic")
	procGetWindowTextLengthW       = user32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW             = user32.NewProc("GetWindowTextW")
	procGetClassNameW              = user32.NewProc("GetClassNameW")
	procOpenProcess                = kernel32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW = kernel32.NewProc("QueryFullProcessImageNameW")
)

const (
	swRestore                      = 9
	processQueryLimitedInformation = 0x1000
	uiWindowTitleNeedle            = "Mihomo App Router"
)

var knownBrowserExes = map[string]bool{
	"chrome.exe":      true,
	"msedge.exe":      true,
	"firefox.exe":     true,
	"brave.exe":       true,
	"vivaldi.exe":     true,
	"opera.exe":       true,
	"arc.exe":         true,
	"chromium.exe":    true,
	"browser.exe":     true,
	"360chrome.exe":   true,
	"360chromex.exe":  true,
	"qqbrowser.exe":   true,
	"centbrowser.exe": true,
	"floorp.exe":      true,
	"zen.exe":         true,
	"waterfox.exe":    true,
	"librewolf.exe":   true,
	"whale.exe":       true,
	"yandex.exe":      true,
	"thorium.exe":     true,
	"edge.exe":        true,
	"iexplore.exe":    true,
}

var knownNonBrowserExes = map[string]bool{
	"explorer.exe":          true,
	"code.exe":              true,
	"cursor.exe":            true,
	"notepad.exe":           true,
	"windowsterminal.exe":   true,
	"mihomo-app-router.exe": true,
}

func windowTitleMatchesUI(title, needle string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	n := strings.ToLower(strings.TrimSpace(needle))
	if t == "" || n == "" {
		return false
	}
	return strings.Contains(t, n)
}

func isLikelyBrowserWindow(exeBaseName, className, title string) bool {
	base := strings.ToLower(strings.TrimSpace(exeBaseName))
	cls := strings.ToLower(strings.TrimSpace(className))

	if knownBrowserExes[base] {
		return true
	}
	if knownNonBrowserExes[base] {
		return false
	}
	if cls == "mozillawindowclass" {
		return true
	}
	if base == "" && cls == "chrome_widgetwin_1" && (strings.Contains(title, " - ") || strings.Contains(title, " — ")) {
		return true
	}
	return false
}

func getWindowTextString(hwnd uintptr) string {
	length, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if length <= 0 || length > 1024 {
		return ""
	}
	buf := make([]uint16, length+1)
	ret, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:ret])
}

func getWindowClassName(hwnd uintptr) string {
	var buf [256]uint16
	ret, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ret == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:ret])
}

func getProcessExeBaseName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	hProc, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if hProc == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(hProc))

	var buf [1024]uint16
	size := uint32(len(buf))
	ret, _, _ := procQueryFullProcessImageNameW.Call(
		hProc,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret == 0 || size == 0 {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(buf[:size]))
}

var (
	enumUIWindowMu     sync.Mutex
	enumUIWindowOnce   sync.Once
	enumUIWindowCB     uintptr
	enumTargetTitle    string
	enumSelfPID        uint32
	enumFoundHWND      uintptr
)

func enumUIWindowProc(hwnd, _ uintptr) uintptr {
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return 1
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == enumSelfPID {
		return 1
	}
	title := getWindowTextString(hwnd)
	if !windowTitleMatchesUI(title, enumTargetTitle) {
		return 1
	}
	className := getWindowClassName(hwnd)
	exeBase := getProcessExeBaseName(pid)
	if isLikelyBrowserWindow(exeBase, className, title) {
		enumFoundHWND = hwnd
		return 0
	}
	return 1
}

func focusWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}

	curTID, _, _ := procGetCurrentThreadId.Call()
	fgWnd, _, _ := procGetForegroundWindow.Call()
	var fgTID uintptr
	if fgWnd != 0 {
		fgTID, _, _ = procGetWindowThreadProcessId.Call(fgWnd, 0)
	}
	targetTID, _, _ := procGetWindowThreadProcessId.Call(hwnd, 0)

	attachedFg := false
	attachedTarget := false
	if fgTID != 0 && fgTID != curTID {
		r, _, _ := procAttachThreadInput.Call(curTID, fgTID, 1)
		attachedFg = r != 0
	}
	if targetTID != 0 && targetTID != curTID && targetTID != fgTID {
		r, _, _ := procAttachThreadInput.Call(curTID, targetTID, 1)
		attachedTarget = r != 0
	}

	procBringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)

	if attachedTarget {
		procAttachThreadInput.Call(curTID, targetTID, 0)
	}
	if attachedFg {
		procAttachThreadInput.Call(curTID, fgTID, 0)
	}
	return true
}

// FocusExistingUIWindow searches visible browser windows for an active Mihomo App Router tab and brings it to front.
func FocusExistingUIWindow() bool {
	enumUIWindowOnce.Do(func() {
		enumUIWindowCB = syscall.NewCallback(enumUIWindowProc)
	})

	enumUIWindowMu.Lock()
	enumTargetTitle = uiWindowTitleNeedle
	enumSelfPID = uint32(os.Getpid())
	enumFoundHWND = 0
	procEnumWindows.Call(enumUIWindowCB, 0)
	found := enumFoundHWND
	enumUIWindowMu.Unlock()

	if found == 0 {
		return false
	}
	return focusWindow(found)
}

// OpenOrFocusUI brings an existing Mihomo App Router browser window to front, or opens rawURL if none is found.
func OpenOrFocusUI(rawURL string) error {
	if FocusExistingUIWindow() {
		return nil
	}
	return OpenURL(rawURL)
}
