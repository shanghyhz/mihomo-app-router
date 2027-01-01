//go:build windows

package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image/png"
	"math"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

//go:embed assets/tray-light.png
var trayLightPNG []byte

//go:embed assets/tray-dark.png
var trayDarkPNG []byte

var (
	user32                     = syscall.NewLazyDLL("user32.dll")
	gdi32                      = syscall.NewLazyDLL("gdi32.dll")
	procGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	procLstrcmpiW              = kernel32.NewProc("lstrcmpiW")
	procRegisterClassExW       = user32.NewProc("RegisterClassExW")
	procCreateWindowExW        = user32.NewProc("CreateWindowExW")
	procDestroyWindow          = user32.NewProc("DestroyWindow")
	procDefWindowProcW         = user32.NewProc("DefWindowProcW")
	procGetMessageW            = user32.NewProc("GetMessageW")
	procTranslateMessage       = user32.NewProc("TranslateMessage")
	procDispatchMessageW       = user32.NewProc("DispatchMessageW")
	procPostMessageW           = user32.NewProc("PostMessageW")
	procPostQuitMessage        = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32.NewProc("AppendMenuW")
	procDestroyMenu            = user32.NewProc("DestroyMenu")
	procTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	procGetDoubleClickTime     = user32.NewProc("GetDoubleClickTime")
	procCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	procDestroyIcon            = user32.NewProc("DestroyIcon")
	procShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procCreateBitmap           = gdi32.NewProc("CreateBitmap")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
)

const (
	wsOverlappedWindow = 0x00CF0000

	wmDestroy       = 0x0002
	wmNull          = 0x0000
	wmSettingChange = 0x001A
	wmCommand       = 0x0111
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmContextMenu   = 0x007B
	wmApp           = 0x8000
	wmTrayCallback  = wmApp + 1
	wmUpdateStatus  = wmApp + 2
	wmTrayClose     = wmApp + 3

	smCxSmIcon = 49

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString       = 0x00000000
	mfGrayed       = 0x00000001
	mfSeparator    = 0x00000800
	tpmRightBtn    = 0x0002
	tpmBottomAlign = 0x0020

	idMenuStatus  = 1001
	idMenuOpenUI  = 1002
	idMenuToggle  = 1003
	idMenuRestart = 1004
	idMenuQuit    = 1005

	biRGB        = 0
	dibRGBColors = 0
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

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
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
	GuidItem         comGUID
	HBalloonIcon     uintptr
}

type iconInfo struct {
	FIcon    uint32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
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

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

// TrayCallbacks defines actions invoked from the Windows system tray icon.
type TrayCallbacks struct {
	OnOpenUI      func()
	OnToggleCore  func()
	OnRestartCore func()
	OnQuit        func()
	IsRunning     func() bool
}

// TrayApp manages a hidden Win32 window and its theme-aware system tray icon.
type TrayApp struct {
	cb               TrayCallbacks
	hwnd             uintptr
	iconLightStopped uintptr
	iconLightRunning uintptr
	iconDarkStopped  uintptr
	iconDarkRunning  uintptr
	lightTheme       bool
	taskbarCreated   uint32
	mu               sync.Mutex
	closed           bool
	lastOpenAt       time.Time
	openCooldown     time.Duration
}

func trayOpenCooldown() time.Duration {
	ms, _, _ := procGetDoubleClickTime.Call()
	cd := time.Duration(ms)*time.Millisecond + 250*time.Millisecond
	if cd < 800*time.Millisecond {
		cd = 800 * time.Millisecond
	}
	if cd < 600*time.Millisecond {
		cd = 600 * time.Millisecond
	}
	if cd > 1500*time.Millisecond {
		cd = 1500 * time.Millisecond
	}
	return cd
}

func (t *TrayApp) shouldTriggerOpenUI(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	cd := t.openCooldown
	if cd <= 0 {
		cd = trayOpenCooldown()
	}
	if !t.lastOpenAt.IsZero() && now.Sub(t.lastOpenAt) < cd {
		return false
	}
	t.lastOpenAt = now
	return true
}

func (t *TrayApp) triggerOpenUI() {
	if t.cb.OnOpenUI == nil {
		return
	}
	if !t.shouldTriggerOpenUI(time.Now()) {
		return
	}
	go t.cb.OnOpenUI()
}

var (
	globalTrayMu sync.Mutex
	globalTray   *TrayApp
)

// NewTrayApp constructs a tray application instance.
func NewTrayApp(cb TrayCallbacks) *TrayApp {
	return &TrayApp{cb: cb}
}

// isSystemLightTheme reads Windows taskbar theme from HKCU\...\Personalize\SystemUsesLightTheme.
// Returns true when taskbar uses light theme, false for dark theme or on error.
func isSystemLightTheme() bool {
	subKey, err := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	if err != nil {
		return false
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subKey, 0, syscall.KEY_READ, &hKey); err != nil {
		return false
	}
	defer syscall.RegCloseKey(hKey)

	valName, err := syscall.UTF16PtrFromString("SystemUsesLightTheme")
	if err != nil {
		return false
	}
	var data uint32
	dataSize := uint32(4)
	var valType uint32
	err = syscall.RegQueryValueEx(
		hKey,
		valName,
		nil,
		&valType,
		(*byte)(unsafe.Pointer(&data)),
		&dataSize,
	)
	if err != nil || valType != syscall.REG_DWORD {
		return false
	}
	return data != 0
}

// isThemeSettingChange checks whether a WM_SETTINGCHANGE lParam signals a theme change.
func isThemeSettingChange(lParam uintptr) bool {
	if lParam == 0 {
		return true
	}
	target, err := syscall.UTF16PtrFromString("ImmersiveColorSet")
	if err != nil {
		return false
	}
	ret, _, _ := procLstrcmpiW.Call(lParam, uintptr(unsafe.Pointer(target)))
	return ret == 0
}

func trayIconSize() int {
	cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	sz := int(cx)
	if sz < 32 {
		sz = 32
	}
	if sz > 64 {
		sz = 64
	}
	return sz
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func floatToByte(v float64) byte {
	v = clamp01(v)
	return byte(math.Round(v * 255.0))
}

// buildTrayRGBA decodes an embedded PNG, box-resamples it in premultiplied RGBA space
// to size x size, optionally composites a bottom-right emerald status dot, and returns
// premultiplied BGRA uint32 pixels suitable for a top-down 32-bit Win32 DIB section.
func buildTrayRGBA(pngData []byte, size int, lightTheme, running bool) ([]uint32, error) {
	if size <= 0 {
		return nil, fmt.Errorf("无效图标尺寸: %d", size)
	}
	src, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("解码托盘图标失败: %w", err)
	}
	b := src.Bounds()
	srcW := b.Dx()
	srcH := b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return nil, fmt.Errorf("托盘图标尺寸无效: %dx%d", srcW, srcH)
	}

	type rgbaF struct{ r, g, b, a float64 }
	buf := make([]rgbaF, size*size)

	// Exact area-averaging (box filter) in premultiplied RGBA space.
	scaleX := float64(srcW) / float64(size)
	scaleY := float64(srcH) / float64(size)
	for dy := 0; dy < size; dy++ {
		sy0 := float64(dy) * scaleY
		sy1 := float64(dy+1) * scaleY
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 > srcH {
			iy1 = srcH
		}
		for dx := 0; dx < size; dx++ {
			sx0 := float64(dx) * scaleX
			sx1 := float64(dx+1) * scaleX
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 > srcW {
				ix1 = srcW
			}

			var sumR, sumG, sumB, sumA, sumW float64
			for sy := iy0; sy < iy1; sy++ {
				wy := math.Min(float64(sy+1), sy1) - math.Max(float64(sy), sy0)
				if wy <= 0 {
					continue
				}
				for sx := ix0; sx < ix1; sx++ {
					wx := math.Min(float64(sx+1), sx1) - math.Max(float64(sx), sx0)
					if wx <= 0 {
						continue
					}
					w := wx * wy
					cr, cg, cb, ca := src.At(b.Min.X+sx, b.Min.Y+sy).RGBA()
					// image.Color.RGBA() is already premultiplied in [0..65535].
					sumR += (float64(cr) / 65535.0) * w
					sumG += (float64(cg) / 65535.0) * w
					sumB += (float64(cb) / 65535.0) * w
					sumA += (float64(ca) / 65535.0) * w
					sumW += w
				}
			}
			if sumW > 0 {
				buf[dy*size+dx] = rgbaF{
					r: sumR / sumW,
					g: sumG / sumW,
					b: sumB / sumW,
					a: sumA / sumW,
				}
			}
		}
	}

	if running {
		cx := float64(size) * 0.76
		cy := float64(size) * 0.76
		ringR := float64(size) * 0.23
		dotR := float64(size) * 0.165

		var haloR, haloG, haloB, haloA float64
		var dotCr, dotCg, dotCb float64
		if lightTheme {
			// Crisp white halo + high-contrast emerald dot on light icon.
			haloR, haloG, haloB, haloA = 1.0, 1.0, 1.0, 0.95
			dotCr, dotCg, dotCb = 0x16/255.0, 0xA3/255.0, 0x4A/255.0
		} else {
			// Deep obsidian halo + vibrant emerald dot on dark icon.
			haloR, haloG, haloB, haloA = 0x09/255.0, 0x09/255.0, 0x0B/255.0, 0.96
			dotCr, dotCg, dotCb = 0x22/255.0, 0xC5/255.0, 0x5E/255.0
		}

		sourceOver := func(dst rgbaF, sr, sg, sb, sa float64) rgbaF {
			inv := 1.0 - sa
			return rgbaF{
				r: sr*sa + dst.r*inv,
				g: sg*sa + dst.g*inv,
				b: sb*sa + dst.b*inv,
				a: sa + dst.a*inv,
			}
		}

		for y := 0; y < size; y++ {
			py := float64(y) + 0.5
			for x := 0; x < size; x++ {
				px := float64(x) + 0.5
				dist := math.Hypot(px-cx, py-cy)
				ringCov := clamp01(ringR + 0.5 - dist)
				dotCov := clamp01(dotR + 0.5 - dist)
				if ringCov <= 0 && dotCov <= 0 {
					continue
				}
				p := buf[y*size+x]
				if ringCov > 0 {
					p = sourceOver(p, haloR, haloG, haloB, haloA*ringCov)
				}
				if dotCov > 0 {
					p = sourceOver(p, dotCr, dotCg, dotCb, dotCov)
				}
				buf[y*size+x] = p
			}
		}
	}

	pixels := make([]uint32, size*size)
	for i, p := range buf {
		a := floatToByte(p.a)
		pr := floatToByte(math.Min(p.r, p.a))
		pg := floatToByte(math.Min(p.g, p.a))
		pb := floatToByte(math.Min(p.b, p.a))
		pixels[i] = uint32(a)<<24 | uint32(pr)<<16 | uint32(pg)<<8 | uint32(pb)
	}
	return pixels, nil
}

func makeTrayIcon(pngData []byte, size int, lightTheme, running bool) (uintptr, error) {
	srcPixels, err := buildTrayRGBA(pngData, size, lightTheme, running)
	if err != nil {
		return 0, err
	}

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(size)
	bmi.BmiHeader.BiHeight = -int32(size) // top-down DIB
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var bits unsafe.Pointer
	hColor, _, callErr := procCreateDIBSection.Call(
		0,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if hColor == 0 || bits == nil {
		return 0, fmt.Errorf("CreateDIBSection 失败: %v", callErr)
	}
	defer procDeleteObject.Call(hColor)

	dstPixels := unsafe.Slice((*uint32)(bits), size*size)
	copy(dstPixels, srcPixels)

	hMask, _, _ := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	if hMask == 0 {
		return 0, fmt.Errorf("CreateBitmap 失败")
	}
	defer procDeleteObject.Call(hMask)

	ii := iconInfo{
		FIcon:    1,
		HbmMask:  hMask,
		HbmColor: hColor,
	}
	hIcon, _, iconErr := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	if hIcon == 0 {
		return 0, fmt.Errorf("CreateIconIndirect 失败: %v", iconErr)
	}
	return hIcon, nil
}

func (t *TrayApp) selectIcon(lightTheme, running bool) uintptr {
	if lightTheme {
		if running {
			return t.iconLightRunning
		}
		return t.iconLightStopped
	}
	if running {
		return t.iconDarkRunning
	}
	return t.iconDarkStopped
}

func (t *TrayApp) tipAndIcon(running bool) (string, uintptr) {
	icon := t.selectIcon(t.lightTheme, running)
	if running {
		return "Mihomo App Router - 运行中", icon
	}
	return "Mihomo App Router - 已停止", icon
}

func (t *TrayApp) setNotifyIcon(msg uint32) {
	running := false
	if t.cb.IsRunning != nil {
		running = t.cb.IsRunning()
	}
	tip, icon := t.tipAndIcon(running)
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	nid.HIcon = icon
	copyUTF16(nid.SzTip[:], tip)
	procShellNotifyIconW.Call(uintptr(msg), uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayApp) deleteNotifyIcon() {
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = t.hwnd
	nid.UID = 1
	procShellNotifyIconW.Call(uintptr(nimDelete), uintptr(unsafe.Pointer(&nid)))
}

func copyUTF16(dst []uint16, s string) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}

func (t *TrayApp) showMenu() {
	running := false
	if t.cb.IsRunning != nil {
		running = t.cb.IsRunning()
	}
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendText := func(flags uintptr, id uintptr, text string) {
		ptr, _ := syscall.UTF16PtrFromString(text)
		procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(ptr)))
	}

	if running {
		appendText(mfString|mfGrayed, idMenuStatus, "状态: 运行中")
	} else {
		appendText(mfString|mfGrayed, idMenuStatus, "状态: 已停止")
	}
	procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	appendText(mfString, idMenuOpenUI, "打开配置面板")
	if running {
		appendText(mfString, idMenuToggle, "停止代理")
	} else {
		appendText(mfString, idMenuToggle, "启动代理")
	}
	appendText(mfString, idMenuRestart, "重启内核")
	procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	appendText(mfString, idMenuQuit, "退出")

	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(t.hwnd)
	procTrackPopupMenu.Call(hMenu, tpmRightBtn|tpmBottomAlign, uintptr(pt.X), uintptr(pt.Y), 0, t.hwnd, 0)
	procPostMessageW.Call(t.hwnd, wmNull, 0, 0)
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	globalTrayMu.Lock()
	t := globalTray
	globalTrayMu.Unlock()

	if t != nil {
		if t.taskbarCreated != 0 && msg == t.taskbarCreated {
			t.lightTheme = isSystemLightTheme()
			t.setNotifyIcon(nimAdd)
			return 0
		}
		switch msg {
		case wmSettingChange:
			if isThemeSettingChange(lParam) {
				light := isSystemLightTheme()
				if light != t.lightTheme {
					t.lightTheme = light
					t.setNotifyIcon(nimModify)
				}
			}
		case wmTrayCallback:
			switch uint32(lParam) {
			case wmLButtonUp, wmLButtonDblClk:
				t.triggerOpenUI()
			case wmRButtonUp, wmContextMenu:
				t.showMenu()
			}
			return 0
		case wmUpdateStatus:
			t.setNotifyIcon(nimModify)
			return 0
		case wmCommand:
			switch uint32(wParam & 0xFFFF) {
			case idMenuOpenUI:
				t.triggerOpenUI()
			case idMenuToggle:
				if t.cb.OnToggleCore != nil {
					go t.cb.OnToggleCore()
				}
			case idMenuRestart:
				if t.cb.OnRestartCore != nil {
					go t.cb.OnRestartCore()
				}
			case idMenuQuit:
				if t.cb.OnQuit != nil {
					go t.cb.OnQuit()
				}
				t.Quit()
			}
			return 0
		case wmTrayClose:
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			t.deleteNotifyIcon()
			procPostQuitMessage.Call(0)
			return 0
		}
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func (t *TrayApp) destroyIcons() {
	for _, h := range []*uintptr{&t.iconLightStopped, &t.iconLightRunning, &t.iconDarkStopped, &t.iconDarkRunning} {
		if *h != 0 {
			procDestroyIcon.Call(*h)
			*h = 0
		}
	}
}

// Run blocks on the Win32 message loop until Quit is called.
func (t *TrayApp) Run() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	iconSize := trayIconSize()
	var err error
	t.iconLightStopped, err = makeTrayIcon(trayLightPNG, iconSize, true, false)
	if err != nil {
		t.destroyIcons()
		return err
	}
	t.iconLightRunning, err = makeTrayIcon(trayLightPNG, iconSize, true, true)
	if err != nil {
		t.destroyIcons()
		return err
	}
	t.iconDarkStopped, err = makeTrayIcon(trayDarkPNG, iconSize, false, false)
	if err != nil {
		t.destroyIcons()
		return err
	}
	t.iconDarkRunning, err = makeTrayIcon(trayDarkPNG, iconSize, false, true)
	if err != nil {
		t.destroyIcons()
		return err
	}
	defer t.destroyIcons()

	t.lightTheme = isSystemLightTheme()

	globalTrayMu.Lock()
	globalTray = t
	globalTrayMu.Unlock()
	defer func() {
		globalTrayMu.Lock()
		if globalTray == t {
			globalTray = nil
		}
		globalTrayMu.Unlock()
	}()

	taskbarStr, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskbarStr)))
	t.taskbarCreated = uint32(tbMsg)

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("MihomoAppRouterTrayWindowClass")
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(trayWndProc),
		HInstance:     hInst,
		LpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	title, _ := syscall.UTF16PtrFromString("MihomoAppRouterTray")
	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		wsOverlappedWindow,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW 失败: %v", createErr)
	}
	t.mu.Lock()
	t.hwnd = hwnd
	t.mu.Unlock()

	t.setNotifyIcon(nimAdd)

	var m winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return nil
}

// UpdateStatus refreshes the tray icon and tooltip to match core state.
func (t *TrayApp) UpdateStatus() {
	t.mu.Lock()
	hwnd := t.hwnd
	closed := t.closed
	t.mu.Unlock()
	if hwnd != 0 && !closed {
		procPostMessageW.Call(hwnd, wmUpdateStatus, 0, 0)
	}
}

// Quit closes the tray window and ends the Run loop.
func (t *TrayApp) Quit() {
	t.mu.Lock()
	hwnd := t.hwnd
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmTrayClose, 0, 0)
	}
}
