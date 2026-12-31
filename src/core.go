package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// CoreStatus describes the runtime state of the managed mihomo.exe process.
type CoreStatus struct {
	Running        bool   `json:"running"`
	PID            int    `json:"pid"`
	StartedAt      string `json:"startedAt,omitempty"`
	ControllerAddr string `json:"controllerAddr,omitempty"`
	LastError      string `json:"lastError,omitempty"`
}

// LogEntry holds a single log line from mihomo or the launcher.
type LogEntry struct {
	Time string `json:"time"`
	Line string `json:"line"`
}

// CoreManager owns the mihomo.exe subprocess lifecycle, logs, and API access.
type CoreManager struct {
	baseDir     string
	onStatus    func(running bool)
	mu          sync.Mutex
	cmd         *exec.Cmd
	job         *JobObject
	running     bool
	pid         int
	startedAt   time.Time
	controller  string
	secret      string
	lastError   string
	exitedCh    chan struct{}
	httpClient  *http.Client
	logMu                   sync.Mutex
	logs                    []LogEntry
	maxLogs                 int
	preferredControllerPort int
	preferredDNSPort        int
}

// NewCoreManager creates a manager targeting baseDir\mihomo.exe.
func NewCoreManager(baseDir string, onStatus func(running bool)) *CoreManager {
	return &CoreManager{
		baseDir:                 baseDir,
		onStatus:                onStatus,
		maxLogs:                 300,
		httpClient:              &http.Client{Timeout: 3 * time.Second},
		preferredControllerPort: 19090,
		preferredDNSPort:        1053,
	}
}

// SetPreferredPorts configures preferred local controller and DNS ports (0 = auto).
func (m *CoreManager) SetPreferredPorts(controllerPort, dnsPort int) {
	m.mu.Lock()
	m.preferredControllerPort = controllerPort
	m.preferredDNSPort = dnsPort
	m.mu.Unlock()
}

// CoreDir returns the directory containing mihomo.exe, preferring core\ with
// automatic fallback to baseDir for legacy flat layouts.
func (m *CoreManager) CoreDir() string {
	sub := filepath.Join(m.baseDir, "core")
	if _, err := os.Stat(filepath.Join(sub, "mihomo.exe")); err == nil {
		return sub
	}
	if _, err := os.Stat(filepath.Join(m.baseDir, "mihomo.exe")); err == nil {
		return m.baseDir
	}
	return sub
}

func (m *CoreManager) ConfigDir() string {
	return filepath.Join(m.baseDir, "config")
}

func (m *CoreManager) MihomoPath() string {
	return filepath.Join(m.CoreDir(), "mihomo.exe")
}

func (m *CoreManager) WintunPath() string {
	p := filepath.Join(m.CoreDir(), "wintun.dll")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	legacy := filepath.Join(m.baseDir, "wintun.dll")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return p
}

func (m *CoreManager) ConfigPath() string {
	return filepath.Join(m.ConfigDir(), "mihomo.yaml")
}

func (m *CoreManager) MihomoFound() bool {
	_, err := os.Stat(m.MihomoPath())
	return err == nil
}

func (m *CoreManager) WintunFound() bool {
	_, err := os.Stat(m.WintunPath())
	return err == nil
}

func (m *CoreManager) appendLog(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	entry := LogEntry{
		Time: time.Now().Format("15:04:05"),
		Line: line,
	}
	m.logMu.Lock()
	m.logs = append(m.logs, entry)
	if len(m.logs) > m.maxLogs {
		m.logs = append([]LogEntry(nil), m.logs[len(m.logs)-m.maxLogs:]...)
	}
	m.logMu.Unlock()
}

// Logs returns a snapshot of the most recent log lines (up to limit).
func (m *CoreManager) Logs(limit int) []LogEntry {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	if limit <= 0 || limit >= len(m.logs) {
		out := make([]LogEntry, len(m.logs))
		copy(out, m.logs)
		return out
	}
	out := make([]LogEntry, limit)
	copy(out, m.logs[len(m.logs)-limit:])
	return out
}

// Status returns the current runtime status.
func (m *CoreManager) Status() CoreStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := CoreStatus{
		Running:        m.running,
		PID:            m.pid,
		ControllerAddr: m.controller,
		LastError:      m.lastError,
	}
	if m.running && !m.startedAt.IsZero() {
		st.StartedAt = m.startedAt.Format(time.RFC3339)
	}
	return st
}

// IsRunning returns whether mihomo.exe is currently alive.
func (m *CoreManager) IsRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func pickLocalTCPAddr(preferredPort int) (string, error) {
	if preferredPort > 0 && preferredPort <= 65535 {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", preferredPort))
		if err == nil {
			addr := ln.Addr().String()
			_ = ln.Close()
			return addr, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

func isLocalTCPAndUDPFree(addr string) bool {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return false
	}
	pc, err := net.ListenPacket("udp", addr)
	_ = ln.Close()
	if err != nil {
		return false
	}
	_ = pc.Close()
	return true
}

func pickLocalDNSAddr(preferredPort int) (string, error) {
	if preferredPort > 0 && preferredPort <= 65535 {
		addr := fmt.Sprintf("127.0.0.1:%d", preferredPort)
		if isLocalTCPAndUDPFree(addr) {
			return addr, nil
		}
	}
	var lastAddr string
	for i := 0; i < 10; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		addr := ln.Addr().String()
		pc, udpErr := net.ListenPacket("udp", addr)
		_ = ln.Close()
		lastAddr = addr
		if udpErr == nil {
			_ = pc.Close()
			return addr, nil
		}
	}
	if lastAddr != "" {
		return lastAddr, nil
	}
	return "", errors.New("无法分配空闲本地 DNS 端口")
}

func randomSecret() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Start generates mihomo.yaml and starts mihomo.exe in the background.
func (m *CoreManager) Start(s Settings) error {
	s = NormalizeSettings(s)
	if err := ValidateSettings(s); err != nil {
		return err
	}
	if !m.MihomoFound() {
		return fmt.Errorf("未找到 mihomo.exe，请将其放在 %s", m.CoreDir())
	}
	if !m.WintunFound() {
		return fmt.Errorf("未找到 wintun.dll，TUN 虚拟网卡需要它与 mihomo.exe 同目录 (%s)", m.CoreDir())
	}
	if !IsElevated() {
		return errors.New("创建 TUN 虚拟网卡需要管理员权限，请以管理员身份运行本程序")
	}

	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}

	controllerAddr, err := pickLocalTCPAddr(m.preferredControllerPort)
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("分配本地控制端口失败: %w", err)
	}
	dnsAddr, err := pickLocalDNSAddr(m.preferredDNSPort)
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("分配本地 DNS 端口失败: %w", err)
	}
	secret := randomSecret()
	yamlContent := GenerateMihomoYAML(s, controllerAddr, dnsAddr, secret)
	if err := os.MkdirAll(m.ConfigDir(), 0755); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("创建 config 目录失败: %w", err)
	}
	if err := os.WriteFile(m.ConfigPath(), []byte(yamlContent), 0600); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("写入 mihomo.yaml 失败: %w", err)
	}

	if m.job == nil {
		if j, err := NewKillOnCloseJob(); err == nil {
			m.job = j
		} else {
			m.appendLog("警告: 创建 JobObject 失败: " + err.Error())
		}
	}

	cmd := exec.Command(m.MihomoPath(), "-d", m.ConfigDir(), "-f", m.ConfigPath())
	cmd.Dir = m.CoreDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("创建 stdout 管道失败: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.mu.Unlock()
		return fmt.Errorf("创建 stderr 管道失败: %w", err)
	}

	enabledFolders := 0
	for _, f := range s.Folders {
		if f.Enabled && NormalizeRulePath(f.Path) != "" {
			enabledFolders++
		}
	}
	m.appendLog(fmt.Sprintf("[launcher] 正在启动 mihomo 内核 (API=%s, DNS=%s, 策略=%d, 目录=%d)...", controllerAddr, dnsAddr, len(s.Upstreams), enabledFolders))
	for _, u := range s.Upstreams {
		m.appendLog(fmt.Sprintf("[launcher]   策略 %s -> %s://%s:%d (udp=%t, block_quic=%t)", u.Name, u.Type, u.Server, u.Port, u.UDP, u.BlockQUIC))
	}
	if err := cmd.Start(); err != nil {
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("启动 mihomo.exe 失败: %w", err)
	}

	if m.job != nil {
		if err := m.job.AssignPID(cmd.Process.Pid); err != nil {
			m.appendLog("[launcher] 警告: 绑定 JobObject 失败: " + err.Error())
		}
	}

	exitedCh := make(chan struct{})
	m.cmd = cmd
	m.running = true
	m.pid = cmd.Process.Pid
	m.startedAt = time.Now()
	m.controller = controllerAddr
	m.secret = secret
	m.lastError = ""
	m.exitedCh = exitedCh
	m.mu.Unlock()

	readPipe := func(r io.Reader) {
		sc := bufio.NewScanner(r)
		buf := make([]byte, 0, 64*1024)
		sc.Buffer(buf, 256*1024)
		for sc.Scan() {
			m.appendLog(sc.Text())
		}
	}
	go readPipe(stdout)
	go readPipe(stderr)

	go func() {
		waitErr := cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.running = false
			m.pid = 0
			m.cmd = nil
			if waitErr != nil && m.lastError == "" {
				m.lastError = waitErr.Error()
			}
		}
		m.mu.Unlock()
		if waitErr != nil {
			m.appendLog("[launcher] mihomo 内核已退出: " + waitErr.Error())
		} else {
			m.appendLog("[launcher] mihomo 内核已停止")
		}
		close(exitedCh)
		if m.onStatus != nil {
			m.onStatus(false)
		}
	}()

	// Poll controller /version briefly to confirm startup succeeded.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exitedCh:
			tail := m.lastLogSummary(3)
			errMsg := "mihomo 启动后立即退出"
			if tail != "" {
				errMsg = errMsg + ": " + tail
			}
			m.mu.Lock()
			m.lastError = errMsg
			m.mu.Unlock()
			return errors.New(errMsg)
		default:
		}
		if m.pingController(controllerAddr, secret) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}

	if m.onStatus != nil {
		m.onStatus(true)
	}
	m.appendLog(fmt.Sprintf("[launcher] mihomo 内核已启动 (PID=%d)", m.pid))
	return nil
}

func (m *CoreManager) pingController(addr, secret string) bool {
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/version", nil)
	if err != nil {
		return false
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	client := &http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (m *CoreManager) lastLogSummary(n int) string {
	entries := m.Logs(n)
	if len(entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		parts = append(parts, e.Line)
	}
	return strings.Join(parts, " | ")
}

// Stop terminates mihomo.exe cleanly.
func (m *CoreManager) Stop() error {
	m.mu.Lock()
	cmd := m.cmd
	exitedCh := m.exitedCh
	running := m.running
	m.mu.Unlock()

	if !running || cmd == nil || cmd.Process == nil {
		return nil
	}

	m.appendLog("[launcher] 正在停止 mihomo 内核...")
	_ = cmd.Process.Kill()

	if exitedCh != nil {
		select {
		case <-exitedCh:
		case <-time.After(3 * time.Second):
		}
	}
	if FlushDNSCache() {
		m.appendLog("[launcher] 已刷新 Windows 系统 DNS 缓存")
	}
	return nil
}

// Restart stops and starts mihomo.exe with the given settings.
func (m *CoreManager) Restart(s Settings) error {
	_ = m.Stop()
	return m.Start(s)
}

// Shutdown stops the core and closes the JobObject handle.
func (m *CoreManager) Shutdown() {
	_ = m.Stop()
	m.mu.Lock()
	job := m.job
	m.job = nil
	m.mu.Unlock()
	if job != nil {
		_ = job.Close()
	}
}

// GetConnections fetches raw JSON from Mihomo's /connections endpoint.
func (m *CoreManager) GetConnections() ([]byte, error) {
	m.mu.Lock()
	running := m.running
	addr := m.controller
	secret := m.secret
	m.mu.Unlock()

	if !running || addr == "" {
		return []byte(`{"connections":[]}`), nil
	}

	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/connections", nil)
	if err != nil {
		return nil, err
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
}

// TestUpstream checks TCP reachability and (for SOCKS5) performs the greeting handshake.
func TestUpstream(u UpstreamConfig) (latencyMs int64, ok bool, message string) {
	u.Type = strings.ToLower(strings.TrimSpace(u.Type))
	u.Server = strings.TrimSpace(u.Server)
	if u.Server == "" || u.Port <= 0 || u.Port > 65535 {
		return 0, false, "上游服务器或端口无效"
	}
	addr := net.JoinHostPort(u.Server, fmt.Sprintf("%d", u.Port))
	start := time.Now()
	conn, err := net.DialTimeout("tcp", addr, 4*time.Second)
	if err != nil {
		return time.Since(start).Milliseconds(), false, fmt.Sprintf("TCP 连接失败: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))

	if u.Type != "socks5" {
		return time.Since(start).Milliseconds(), true, fmt.Sprintf("HTTP 代理端口 %s 可达", addr)
	}

	// SOCKS5 greeting
	var greeting []byte
	if u.Username != "" || u.Password != "" {
		greeting = []byte{0x05, 0x02, 0x00, 0x02}
	} else {
		greeting = []byte{0x05, 0x01, 0x00}
	}
	if _, err := conn.Write(greeting); err != nil {
		return time.Since(start).Milliseconds(), false, fmt.Sprintf("发送 SOCKS5 握手失败: %v", err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return time.Since(start).Milliseconds(), false, fmt.Sprintf("读取 SOCKS5 响应失败: %v", err)
	}
	if reply[0] != 0x05 {
		return time.Since(start).Milliseconds(), false, fmt.Sprintf("非 SOCKS5 协议响应 (ver=0x%02x)", reply[0])
	}
	switch reply[1] {
	case 0x00:
		return time.Since(start).Milliseconds(), true, fmt.Sprintf("SOCKS5 握手成功 (%s)", addr)
	case 0x02:
		if u.Username == "" && u.Password == "" {
			return time.Since(start).Milliseconds(), false, "上游要求用户名/密码认证，请填写认证信息"
		}
		if len(u.Username) > 255 || len(u.Password) > 255 {
			return time.Since(start).Milliseconds(), false, "用户名或密码过长"
		}
		auth := make([]byte, 0, 3+len(u.Username)+len(u.Password))
		auth = append(auth, 0x01, byte(len(u.Username)))
		auth = append(auth, u.Username...)
		auth = append(auth, byte(len(u.Password)))
		auth = append(auth, u.Password...)
		if _, err := conn.Write(auth); err != nil {
			return time.Since(start).Milliseconds(), false, fmt.Sprintf("发送 SOCKS5 认证失败: %v", err)
		}
		authReply := make([]byte, 2)
		if _, err := io.ReadFull(conn, authReply); err != nil {
			return time.Since(start).Milliseconds(), false, fmt.Sprintf("读取 SOCKS5 认证响应失败: %v", err)
		}
		if authReply[1] != 0x00 {
			return time.Since(start).Milliseconds(), false, "SOCKS5 用户名或密码错误"
		}
		return time.Since(start).Milliseconds(), true, fmt.Sprintf("SOCKS5 认证握手成功 (%s)", addr)
	case 0xFF:
		return time.Since(start).Milliseconds(), false, "上游拒绝了当前认证方式"
	default:
		return time.Since(start).Milliseconds(), false, fmt.Sprintf("未知 SOCKS5 认证响应 (0x%02x)", reply[1])
	}
}
