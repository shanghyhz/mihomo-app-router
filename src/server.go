package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

//go:embed web/index.html
var indexHTML []byte

// WebServer serves the embedded local Web UI and JSON API strictly on localhost.
type WebServer struct {
	baseDir      string
	settingsPath string
	core         *CoreManager
	port         int
	mu           sync.Mutex
	settings     Settings
}

// NewWebServer constructs a WebServer with initial settings.
func NewWebServer(baseDir, settingsPath string, initial Settings, core *CoreManager) *WebServer {
	return &WebServer{
		baseDir:      baseDir,
		settingsPath: settingsPath,
		settings:     NormalizeSettings(initial),
		core:         core,
	}
}

func (ws *WebServer) SetPort(p int) {
	ws.mu.Lock()
	ws.port = p
	ws.mu.Unlock()
}

func (ws *WebServer) GetSettings() Settings {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.settings
}

func (ws *WebServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", ws.handleIndex)
	mux.HandleFunc("/api/state", ws.handleState)
	mux.HandleFunc("/api/settings", ws.handleSettings)
	mux.HandleFunc("/api/pick-folder", ws.handlePickFolder)
	mux.HandleFunc("/api/pick-file", ws.handlePickFile)
	mux.HandleFunc("/api/inspect-rule", ws.handleInspectRule)
	mux.HandleFunc("/api/autostart", ws.handleAutoStart)
	mux.HandleFunc("/api/core/start", ws.handleCoreStart)
	mux.HandleFunc("/api/core/stop", ws.handleCoreStop)
	mux.HandleFunc("/api/core/restart", ws.handleCoreRestart)
	mux.HandleFunc("/api/test-upstream", ws.handleTestUpstream)
	mux.HandleFunc("/api/connections", ws.handleConnections)
	mux.HandleFunc("/api/logs", ws.handleLogs)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (ws *WebServer) checkLocalOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost"
}

func (ws *WebServer) requirePOST(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "仅支持 POST 请求"})
		return false
	}
	if !ws.checkLocalOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "非本机来源请求被拒绝"})
		return false
	}
	return true
}

func (ws *WebServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
}

func (ws *WebServer) handleState(w http.ResponseWriter, r *http.Request) {
	s := ws.GetSettings()
	stats := InspectFolders(s.Folders)
	ws.mu.Lock()
	activePort := ws.port
	ws.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"settings":           s,
		"folderStats":        stats,
		"core":               ws.core.Status(),
		"isAdmin":            IsElevated(),
		"mihomoFound":        ws.core.MihomoFound(),
		"wintunFound":        ws.core.WintunFound(),
		"baseDir":            ws.baseDir,
		"coreDir":            ws.core.CoreDir(),
		"uiPort":             activePort,
		"launcherConfigFile":   `config\launcher.ini`,
		"builtinFakeIPFilters": BuiltinFakeIPFilters(),
		"autoStartOnBoot":      IsAutoStartEnabled(),
	})
}

func (ws *WebServer) handleSettings(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	var payload struct {
		Settings Settings `json:"settings"`
		Apply    bool     `json:"apply"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数无效: " + err.Error()})
		return
	}
	s := NormalizeSettings(payload.Settings)
	if err := SaveSettings(ws.settingsPath, s); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ws.mu.Lock()
	ws.settings = s
	ws.mu.Unlock()

	restarted := false
	if payload.Apply && ws.core.IsRunning() {
		if err := ws.core.Restart(s); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"ok":          false,
				"error":       "配置已保存，但重启内核失败: " + err.Error(),
				"settings":    s,
				"folderStats": InspectFolders(s.Folders),
			})
			return
		}
		restarted = true
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"settings":    s,
		"folderStats": InspectFolders(s.Folders),
		"restarted":   restarted,
		"core":        ws.core.Status(),
	})
}

func (ws *WebServer) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	path, canceled, err := PickFolder("选择需要代理的应用文件夹")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	if canceled {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"canceled": true,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"canceled": false,
		"path":     path,
		"stat":     InspectFolder(path),
	})
}

func (ws *WebServer) handlePickFile(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	path, canceled, err := PickExeFile("选择需要代理的单个程序 (.exe)")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	if canceled {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":       true,
			"canceled": true,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"canceled": false,
		"path":     path,
		"stat":     InspectFolder(path),
	})
}

func (ws *WebServer) handleInspectRule(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数无效: " + err.Error()})
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "规则路径不能为空"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"detail": InspectRuleExes(req.Path, 300),
	})
}

func (ws *WebServer) handleAutoStart(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数无效: " + err.Error()})
		return
	}
	if err := SetAutoStartEnabled(req.Enabled); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":      false,
			"error":   err.Error(),
			"enabled": IsAutoStartEnabled(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"enabled": IsAutoStartEnabled(),
	})
}

func (ws *WebServer) handleCoreStart(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	s := ws.GetSettings()
	if err := ws.core.Start(s); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"core":  ws.core.Status(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"core": ws.core.Status(),
	})
}

func (ws *WebServer) handleCoreStop(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	if err := ws.core.Stop(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"core":  ws.core.Status(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"core": ws.core.Status(),
	})
}

func (ws *WebServer) handleCoreRestart(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	s := ws.GetSettings()
	if err := ws.core.Restart(s); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"core":  ws.core.Status(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"core": ws.core.Status(),
	})
}

func (ws *WebServer) handleTestUpstream(w http.ResponseWriter, r *http.Request) {
	if !ws.requirePOST(w, r) {
		return
	}
	var req UpstreamConfig
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
	}
	if strings.TrimSpace(req.Server) == "" || req.Port <= 0 {
		s := ws.GetSettings()
		if len(s.Upstreams) > 0 {
			req = s.Upstreams[0]
		}
	}
	latencyMs, ok, message := TestUpstream(req)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        ok,
		"latencyMs": latencyMs,
		"message":   message,
	})
}

func (ws *WebServer) handleConnections(w http.ResponseWriter, r *http.Request) {
	data, err := ws.core.GetConnections()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":          false,
			"error":       fmt.Sprintf("获取连接列表失败: %v", err),
			"connections": []any{},
		})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (ws *WebServer) handleLogs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"logs": ws.core.Logs(200),
	})
}
