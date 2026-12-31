//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	advapi32                  = syscall.NewLazyDLL("advapi32.dll")
	shell32                   = syscall.NewLazyDLL("shell32.dll")
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	dnsapi                    = syscall.NewLazyDLL("dnsapi.dll")
	procOpenProcessToken      = advapi32.NewProc("OpenProcessToken")
	procGetTokenInformation   = advapi32.NewProc("GetTokenInformation")
	procShellExecuteW         = shell32.NewProc("ShellExecuteW")
	procCreateMutexW          = kernel32.NewProc("CreateMutexW")
	procDnsFlushResolverCache = dnsapi.NewProc("DnsFlushResolverCache")
)

const (
	tokenQuery          = 0x0008
	tokenElevationClass = 20
	swShowNormal        = 1
	errorAlreadyExists  = 183
)

type tokenElevation struct {
	TokenIsElevated uint32
}

// IsElevated returns true if the current process runs with Administrator privileges.
func IsElevated() bool {
	var token syscall.Token
	hProc, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	r1, _, _ := procOpenProcessToken.Call(
		uintptr(hProc),
		tokenQuery,
		uintptr(unsafe.Pointer(&token)),
	)
	if r1 == 0 {
		return false
	}
	defer token.Close()

	var elev tokenElevation
	var retLen uint32
	r1, _, _ = procGetTokenInformation.Call(
		uintptr(token),
		tokenElevationClass,
		uintptr(unsafe.Pointer(&elev)),
		unsafe.Sizeof(elev),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 == 0 {
		return false
	}
	return elev.TokenIsElevated != 0
}

// RelaunchElevated starts a new elevated copy of the current executable via UAC.
func RelaunchElevated(args string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(exe)
	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	var argsPtr *uint16
	if args != "" {
		argsPtr, err = syscall.UTF16PtrFromString(args)
		if err != nil {
			return err
		}
	}
	dirPtr, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}

	r1, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		uintptr(unsafe.Pointer(argsPtr)),
		uintptr(unsafe.Pointer(dirPtr)),
		swShowNormal,
	)
	if r1 <= 32 {
		return fmt.Errorf("提权启动失败 (code=%d): %v", r1, callErr)
	}
	return nil
}

// OpenURL opens a URL in the user's default browser.
func OpenURL(rawURL string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	urlPtr, err := syscall.UTF16PtrFromString(rawURL)
	if err != nil {
		return err
	}
	r1, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(urlPtr)),
		0,
		0,
		swShowNormal,
	)
	if r1 <= 32 {
		return fmt.Errorf("打开浏览器失败 (code=%d): %v", r1, callErr)
	}
	return nil
}

// AcquireSingleInstance creates a named Windows mutex to ensure one tray instance.
func AcquireSingleInstance(name string) (syscall.Handle, bool, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	r1, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if r1 == 0 {
		return 0, false, callErr
	}
	if errno, ok := callErr.(syscall.Errno); ok && errno == errorAlreadyExists {
		return syscall.Handle(r1), true, nil
	}
	return syscall.Handle(r1), false, nil
}

// FlushDNSCache flushes the Windows DNS resolver cache to prevent stale Fake-IP entries.
func FlushDNSCache() bool {
	if procDnsFlushResolverCache.Find() != nil {
		return false
	}
	r1, _, _ := procDnsFlushResolverCache.Call()
	return r1 != 0
}
