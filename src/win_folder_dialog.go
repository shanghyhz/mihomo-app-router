//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	ole32                = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procLstrlenW                   = kernel32.NewProc("lstrlenW")
	procRtlMoveMemory              = kernel32.NewProc("RtlMoveMemory")
	procGetCurrentThreadId         = kernel32.NewProc("GetCurrentThreadId")
	procGetForegroundWindow        = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId   = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput          = user32.NewProc("AttachThreadInput")
	procBringWindowToTop           = user32.NewProc("BringWindowToTop")
	procSetWindowPos               = user32.NewProc("SetWindowPos")
	procShowWindow                 = user32.NewProc("ShowWindow")
	procSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidFileOpenDialog = comGUID{0xDC1C5A9C, 0xE88A, 0x4DDE, [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidFileOpenDialog   = comGUID{0xD57C7288, 0xD4AD, 0x4768, [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
)

const (
	coinitApartmentThreaded = 0x2
	coinitDisableOLE1DDE    = 0x4
	clsctxInprocServer      = 0x1

	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	fosFileMustExist   = 0x00001000

	wsPopup         = 0x80000000
	wsExTopmost     = 0x00000008
	wsExTransparent = 0x00000020
	wsExToolWindow  = 0x00000080
	wsExLayered     = 0x00080000
	lwaAlpha        = 0x00000002
	swShow          = 5
	swpNoMove       = 0x0002
	swpNoSize       = 0x0001
	swpShowWindow   = 0x0040
	hwndTopmost     = ^uintptr(0)

	sigdnFileSysPath = 0x80058000

	hrSOk            uint32 = 0x00000000
	hrSFalse         uint32 = 0x00000001
	hrRPCChangedMode uint32 = 0x80010106
	hrCancelled      uint32 = 0x800704C7
)

type comObject struct {
	vtbl *[32]uintptr
}

type comDlgFilterSpec struct {
	Name *uint16
	Spec *uint16
}

var folderDialogMu sync.Mutex

// PickFolder opens the native Windows Explorer folder picker dialog.
func PickFolder(title string) (string, bool, error) {
	return pickPathDialog(title, true)
}

// PickExeFile opens the native Windows Explorer file picker dialog filtered to .exe files.
func PickExeFile(title string) (string, bool, error) {
	return pickPathDialog(title, false)
}

func pickPathDialog(title string, pickFolder bool) (string, bool, error) {
	if !folderDialogMu.TryLock() {
		return "", false, fmt.Errorf("文件或文件夹选择对话框已打开")
	}
	defer folderDialogMu.Unlock()

	type result struct {
		path     string
		canceled bool
		err      error
	}
	ch := make(chan result, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hrInit, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded|coinitDisableOLE1DDE)
		initCode := uint32(hrInit)
		if initCode == hrSOk || initCode == hrSFalse {
			defer procCoUninitialize.Call()
		} else if initCode != hrRPCChangedMode {
			ch <- result{err: fmt.Errorf("CoInitializeEx 失败: 0x%08x", initCode)}
			return
		}

		var dialog *comObject
		hrCreate, _, _ := procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
			0,
			clsctxInprocServer,
			uintptr(unsafe.Pointer(&iidFileOpenDialog)),
			uintptr(unsafe.Pointer(&dialog)),
		)
		if uint32(hrCreate) != hrSOk || dialog == nil {
			ch <- result{err: fmt.Errorf("CoCreateInstance(FileOpenDialog) 失败: 0x%08x", uint32(hrCreate))}
			return
		}
		defer syscall.SyscallN(dialog.vtbl[2], uintptr(unsafe.Pointer(dialog))) // Release

		var opts uint32
		hr, _, _ := syscall.SyscallN(dialog.vtbl[10], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&opts))) // GetOptions
		if uint32(hr) != hrSOk {
			ch <- result{err: fmt.Errorf("GetOptions 失败: 0x%08x", uint32(hr))}
			return
		}
		if pickFolder {
			opts |= fosPickFolders | fosForceFileSystem | fosPathMustExist
		} else {
			opts &^= fosPickFolders
			opts |= fosForceFileSystem | fosPathMustExist | fosFileMustExist
		}
		hr, _, _ = syscall.SyscallN(dialog.vtbl[9], uintptr(unsafe.Pointer(dialog)), uintptr(opts)) // SetOptions
		if uint32(hr) != hrSOk {
			ch <- result{err: fmt.Errorf("SetOptions 失败: 0x%08x", uint32(hr))}
			return
		}

		if !pickFolder {
			exeName, _ := syscall.UTF16PtrFromString("可执行程序 (*.exe)")
			exeSpec, _ := syscall.UTF16PtrFromString("*.exe")
			allName, _ := syscall.UTF16PtrFromString("所有文件 (*.*)")
			allSpec, _ := syscall.UTF16PtrFromString("*.*")
			filters := []comDlgFilterSpec{
				{Name: exeName, Spec: exeSpec},
				{Name: allName, Spec: allSpec},
			}
			_, _, _ = syscall.SyscallN(dialog.vtbl[4], uintptr(unsafe.Pointer(dialog)), uintptr(len(filters)), uintptr(unsafe.Pointer(&filters[0]))) // SetFileTypes
			_, _, _ = syscall.SyscallN(dialog.vtbl[5], uintptr(unsafe.Pointer(dialog)), 1)                                                            // SetFileTypeIndex (1-based)
			runtime.KeepAlive(exeName)
			runtime.KeepAlive(exeSpec)
			runtime.KeepAlive(allName)
			runtime.KeepAlive(allSpec)
			runtime.KeepAlive(filters)
		}

		if title != "" {
			if titlePtr, err := syscall.UTF16PtrFromString(title); err == nil {
				_, _, _ = syscall.SyscallN(dialog.vtbl[17], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(titlePtr))) // SetTitle
			}
		}

		ownerHwnd := createTopmostDialogOwner()
		if ownerHwnd != 0 {
			defer procDestroyWindow.Call(ownerHwnd)
		}

		hr, _, _ = syscall.SyscallN(dialog.vtbl[3], uintptr(unsafe.Pointer(dialog)), ownerHwnd) // Show(ownerHwnd)
		if uint32(hr) == hrCancelled {
			ch <- result{canceled: true}
			return
		}
		if uint32(hr) != hrSOk {
			label := "打开文件对话框失败"
			if pickFolder {
				label = "打开文件夹对话框失败"
			}
			ch <- result{err: fmt.Errorf("%s: 0x%08x", label, uint32(hr))}
			return
		}

		var item *comObject
		hr, _, _ = syscall.SyscallN(dialog.vtbl[20], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&item))) // GetResult
		if uint32(hr) != hrSOk || item == nil {
			ch <- result{err: fmt.Errorf("GetResult 失败: 0x%08x", uint32(hr))}
			return
		}
		defer syscall.SyscallN(item.vtbl[2], uintptr(unsafe.Pointer(item))) // Release

		var pszName uintptr
		hr, _, _ = syscall.SyscallN(item.vtbl[5], uintptr(unsafe.Pointer(item)), sigdnFileSysPath, uintptr(unsafe.Pointer(&pszName))) // GetDisplayName
		if uint32(hr) != hrSOk || pszName == 0 {
			ch <- result{err: fmt.Errorf("GetDisplayName 失败: 0x%08x", uint32(hr))}
			return
		}
		defer procCoTaskMemFree.Call(pszName)

		selected := utf16PtrToString(pszName)
		ch <- result{path: NormalizeFolderPath(selected)}
	}()

	res := <-ch
	return res.path, res.canceled, res.err
}

func createTopmostDialogOwner() uintptr {
	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	className, err := syscall.UTF16PtrFromString("STATIC")
	if err != nil {
		return 0
	}
	title, err := syscall.UTF16PtrFromString("")
	if err != nil {
		return 0
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	exStyle := uintptr(wsExTopmost | wsExToolWindow | wsExLayered | wsExTransparent)
	hwnd, _, _ := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		uintptr(int32(pt.X)),
		uintptr(int32(pt.Y)),
		1, 1,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return 0
	}

	procSetLayeredWindowAttributes.Call(hwnd, 0, 0, lwaAlpha)
	procShowWindow.Call(hwnd, swShow)
	procSetWindowPos.Call(hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpShowWindow)

	fgHwnd, _, _ := procGetForegroundWindow.Call()
	var fgTid uintptr
	if fgHwnd != 0 {
		fgTid, _, _ = procGetWindowThreadProcessId.Call(fgHwnd, 0)
	}
	curTid, _, _ := procGetCurrentThreadId.Call()

	attached := false
	if fgTid != 0 && fgTid != curTid {
		r, _, _ := procAttachThreadInput.Call(curTid, fgTid, 1)
		attached = r != 0
	}
	procSetForegroundWindow.Call(hwnd)
	procBringWindowToTop.Call(hwnd)
	if attached {
		procAttachThreadInput.Call(curTid, fgTid, 0)
	}
	return hwnd
}

func utf16PtrToString(p uintptr) string {
	if p == 0 {
		return ""
	}
	n, _, _ := procLstrlenW.Call(p)
	if n == 0 {
		return ""
	}
	if n > 32768 {
		n = 32768
	}
	buf := make([]uint16, n)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, n*2)
	return syscall.UTF16ToString(buf)
}
