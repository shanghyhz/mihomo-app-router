//go:build windows

package main

import (
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	noElevate := flag.Bool("no-elevate", false, "Do not trigger UAC elevation")
	noTray := flag.Bool("no-tray", false, "Run headless without Windows system tray icon")
	noBrowser := flag.Bool("no-browser", false, "Do not open Web UI in browser on startup")
	uiPortFlag := flag.Int("ui-port", 0, "Override local Web UI port")
	autoStartFlag := flag.Bool("auto-start", false, "Start mihomo core automatically on launch")
	flag.Parse()

	exePath, err := os.Executable()
	if err != nil {
		return
	}
	baseDir := filepath.Dir(exePath)
	configDir := filepath.Join(baseDir, "config")
	_ = os.MkdirAll(configDir, 0755)
	settingsPath := filepath.Join(configDir, "settings.json")
	launcherPath := filepath.Join(configDir, "launcher.ini")
	runtimeURLPath := filepath.Join(configDir, ".ui-url")

	// Seamless one-time migration from legacy root config files.
	copyIfMissing := func(dst, src string) {
		if _, err := os.Stat(dst); err == nil {
			return
		}
		if data, err := os.ReadFile(src); err == nil {
			_ = os.WriteFile(dst, data, 0600)
		}
	}
	copyIfMissing(settingsPath, filepath.Join(baseDir, "settings.json"))
	copyIfMissing(launcherPath, filepath.Join(baseDir, "launcher.ini"))

	launcherCfg, _ := EnsureAndLoadLauncherConfig(launcherPath)
	settings, _ := LoadSettings(settingsPath)

	uiPort := settings.UIPort
	if launcherCfg.HasUIPort {
		uiPort = launcherCfg.UIPort
	}
	if *uiPortFlag > 0 && *uiPortFlag <= 65535 {
		uiPort = *uiPortFlag
	}

	// Single-instance check (skip only when running explicit --no-tray test mode).
	if !*noTray {
		mutexHandle, alreadyRunning, err := AcquireSingleInstance(`Local\MihomoAppRouterUI`)
		if err == nil && alreadyRunning {
			if !*noBrowser {
				targetURL := ""
				if raw, readErr := os.ReadFile(runtimeURLPath); readErr == nil {
					targetURL = strings.TrimSpace(string(raw))
				}
				if targetURL == "" {
					fallbackPort := uiPort
					if fallbackPort <= 0 {
						fallbackPort = 17891
					}
					targetURL = fmt.Sprintf("http://127.0.0.1:%d", fallbackPort)
				}
				_ = OpenOrFocusUI(targetURL)
			}
			_ = syscall.CloseHandle(mutexHandle)
			return
		}
		if mutexHandle != 0 {
			defer syscall.CloseHandle(mutexHandle)
		}
	}

	// Auto-elevate for Wintun TUN adapter creation unless disabled.
	if !IsElevated() && !*noElevate {
		args := strings.Join(os.Args[1:], " ")
		if err := RelaunchElevated(args); err == nil {
			return
		}
		// If user canceled UAC, continue so the UI can explain the status.
	}

	var tray *TrayApp
	core := NewCoreManager(baseDir, func(running bool) {
		if tray != nil {
			tray.UpdateStatus()
		}
	})
	core.SetPreferredPorts(launcherCfg.ControllerPort, launcherCfg.DNSPort)
	defer core.Shutdown()

	ws := NewWebServer(baseDir, settingsPath, settings, core)

	var ln net.Listener
	if uiPort > 0 && uiPort <= 65535 {
		ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", uiPort))
	}
	if ln == nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return
		}
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	ws.SetPort(actualPort)
	uiURL := fmt.Sprintf("http://127.0.0.1:%d", actualPort)
	if !*noTray {
		_ = os.WriteFile(runtimeURLPath, []byte(uiURL), 0600)
		defer os.Remove(runtimeURLPath)
	}

	srv := &http.Server{
		Handler:      ws.Handler(),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer srv.Close()

	// Optional auto-start when enabled and prerequisites are ready.
	if (*autoStartFlag || settings.AutoStartCore) && HasEnabledFolder(settings) && core.MihomoFound() && core.WintunFound() && IsElevated() {
		go func() {
			_ = core.Start(ws.GetSettings())
		}()
	}

	if !*noBrowser {
		go func() {
			time.Sleep(150 * time.Millisecond)
			_ = OpenOrFocusUI(uiURL)
		}()
	}

	if *noTray {
		fmt.Printf("Mihomo App Router listening on %s\n", uiURL)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		return
	}

	tray = NewTrayApp(TrayCallbacks{
		OnOpenUI: func() {
			_ = OpenOrFocusUI(uiURL)
		},
		OnToggleCore: func() {
			if core.IsRunning() {
				_ = core.Stop()
			} else {
				_ = core.Start(ws.GetSettings())
			}
			tray.UpdateStatus()
		},
		OnRestartCore: func() {
			_ = core.Restart(ws.GetSettings())
			tray.UpdateStatus()
		},
		OnQuit: func() {
			core.Shutdown()
		},
		IsRunning: func() bool {
			return core.IsRunning()
		},
	})

	_ = tray.Run()
}
