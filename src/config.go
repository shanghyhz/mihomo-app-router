package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// UpstreamConfig describes a named upstream SOCKS5 or HTTP proxy policy.
type UpstreamConfig struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"` // "socks5" or "http"
	Server    string `json:"server"`
	Port      int    `json:"port"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	UDP       bool   `json:"udp"`
	BlockQUIC bool   `json:"block_quic"`
}

// FolderRule represents a directory bound to a specific upstream proxy policy.
type FolderRule struct {
	Path       string `json:"path"`
	Enabled    bool   `json:"enabled"`
	UpstreamID string `json:"upstream_id"`
}

// RuleKind describes how a folder/program rule pattern is matched.
type RuleKind string

const (
	RuleKindFolder         RuleKind = "folder"
	RuleKindExe            RuleKind = "exe"
	RuleKindProcessName    RuleKind = "process_name"
	RuleKindWildcardExe    RuleKind = "wildcard_exe"
	RuleKindWildcardFolder RuleKind = "wildcard_folder"
	RuleKindRegex          RuleKind = "regex"
)

// FolderStat holds runtime inspection info for a folder, .exe, wildcard, process name, or regex rule.
type FolderStat struct {
	Path       string   `json:"path"`
	Kind       RuleKind `json:"kind,omitempty"`
	Exists     bool     `json:"exists"`
	IsFile     bool     `json:"isFile,omitempty"`
	MatchCount int      `json:"matchCount,omitempty"`
	ExeCount   int      `json:"exeCount"`
	Truncated  bool     `json:"truncated"`
	Valid      bool     `json:"valid"`
	Error      string   `json:"error,omitempty"`
}

// RuleExeDetails holds matched executable paths for inspecting a rule in the UI.
type RuleExeDetails struct {
	Path        string   `json:"path"`
	Kind        RuleKind `json:"kind"`
	Exists      bool     `json:"exists"`
	Valid       bool     `json:"valid"`
	Error       string   `json:"error,omitempty"`
	MatchCount  int      `json:"matchCount,omitempty"`
	ExeCount    int      `json:"exeCount"`
	Exes        []string `json:"exes"`
	MatchedDirs []string `json:"matchedDirs,omitempty"`
	Truncated   bool     `json:"truncated"`
}

// Settings holds persisted application preferences (settings.json).
type Settings struct {
	Upstreams     []UpstreamConfig `json:"upstreams"`
	LocalDNS      []string         `json:"local_dns"`
	FakeIPFilter  []string         `json:"fake_ip_filter,omitempty"`
	AutoStartCore bool             `json:"auto_start_core"`
	UIPort        int              `json:"ui_port"`
	Folders       []FolderRule     `json:"folders"`

	// Migration-only fields for reading legacy v1 single-upstream settings.json.
	LegacyUpstream  *UpstreamConfig `json:"upstream,omitempty"`
	LegacyBlockQUIC *bool           `json:"block_quic,omitempty"`
}

// BuiltinFakeIPFilters returns a fresh slice of default domains excluded from Fake-IP.
func BuiltinFakeIPFilters() []string {
	return []string{
		// Local / LAN / router / captive portal
		"*.lan",
		"*.local",
		"*.localdomain",
		"*.localhost",
		"*.home.arpa",
		"router.asus.com",
		"localhost.ptlogin2.qq.com",
		"+.msftconnecttest.com",
		"+.msftncsi.com",
		// NTP
		"time.*.com",
		"time.*.gov",
		"time.*.edu.cn",
		"time.*.apple.com",
		"ntp.*.com",
		"*.ntp.org.cn",
		"+.pool.ntp.org",
		// STUN / Lens
		"stun.*.*",
		"stun.*.*.*",
		"+.stun.*.*",
		"+.stun.*.*.*",
		"+.stun.*.*.*.*",
		"lens.l.google.com",
		// Domestic music / streaming
		"+.music.163.com",
		"*.music.126.net",
		"+.y.qq.com",
		"+.music.tc.qq.com",
		"aqqmusic.tc.qq.com",
		"amobile.music.tc.qq.com",
		"songsearch.kugou.com",
		"trackercdn.kugou.com",
		"*.kuwo.cn",
		"+.music.migu.cn",
		// Console / game network checks
		"+.srv.nintendo.net",
		"+.stun.playstation.net",
		"xbox.*.microsoft.com",
		"+.xboxlive.com",
	}
}

var reservedPolicyNames = map[string]bool{
	"direct":      true,
	"reject":      true,
	"reject-drop": true,
	"pass":        true,
	"compatible":  true,
}

// DefaultSettings returns generic defaults using local system DNS.
func DefaultSettings() Settings {
	return Settings{
		Upstreams: []UpstreamConfig{
			{
				ID:        "default",
				Name:      "默认代理",
				Type:      "socks5",
				Server:    "127.0.0.1",
				Port:      1080,
				UDP:       true,
				BlockQUIC: true,
			},
		},
		LocalDNS:      []string{},
		AutoStartCore: false,
		UIPort:        17891,
		Folders:       []FolderRule{},
	}
}

// FindUpstream locates an upstream policy by ID.
func FindUpstream(s Settings, id string) (UpstreamConfig, bool) {
	for _, u := range s.Upstreams {
		if u.ID == id {
			return u, true
		}
	}
	return UpstreamConfig{}, false
}

// NormalizeSettings cleans, migrates legacy v1 settings, and fills defaults.
func NormalizeSettings(s Settings) Settings {
	d := DefaultSettings()

	// Migrate legacy single-upstream schema seamlessly.
	if len(s.Upstreams) == 0 {
		if s.LegacyUpstream != nil {
			u := *s.LegacyUpstream
			u.ID = "default"
			u.Name = "默认代理"
			if s.LegacyBlockQUIC != nil {
				u.BlockQUIC = *s.LegacyBlockQUIC
			} else {
				u.BlockQUIC = true
			}
			s.Upstreams = []UpstreamConfig{u}
		} else {
			s.Upstreams = append([]UpstreamConfig(nil), d.Upstreams...)
		}
	}
	s.LegacyUpstream = nil
	s.LegacyBlockQUIC = nil

	// Normalize each upstream policy and ensure unique IDs.
	cleanUpstreams := make([]UpstreamConfig, 0, len(s.Upstreams))
	seenIDs := make(map[string]bool)
	nextID := 1
	for _, u := range s.Upstreams {
		u.ID = strings.TrimSpace(u.ID)
		if u.ID == "" || seenIDs[u.ID] {
			for {
				cand := fmt.Sprintf("up-%d", nextID)
				nextID++
				if !seenIDs[cand] {
					u.ID = cand
					break
				}
			}
		}
		seenIDs[u.ID] = true

		u.Type = strings.ToLower(strings.TrimSpace(u.Type))
		if u.Type != "socks5" && u.Type != "http" {
			u.Type = "socks5"
		}
		u.Server = strings.TrimSpace(u.Server)
		if u.Server == "" {
			u.Server = "127.0.0.1"
		}
		if u.Port <= 0 || u.Port > 65535 {
			u.Port = 1080
		}
		u.Username = strings.TrimSpace(u.Username)
		u.Name = strings.TrimSpace(u.Name)
		if u.Name == "" {
			u.Name = fmt.Sprintf("代理-%d", u.Port)
		}
		cleanUpstreams = append(cleanUpstreams, u)
	}
	s.Upstreams = cleanUpstreams

	cleanDNS := make([]string, 0, len(s.LocalDNS))
	seenDNS := make(map[string]bool)
	for _, entry := range s.LocalDNS {
		entry = strings.TrimSpace(entry)
		if entry == "" || seenDNS[entry] {
			continue
		}
		seenDNS[entry] = true
		cleanDNS = append(cleanDNS, entry)
	}
	s.LocalDNS = cleanDNS

	cleanFakeIPFilter := make([]string, 0, len(s.FakeIPFilter))
	seenFakeIPFilter := make(map[string]bool)
	for _, entry := range s.FakeIPFilter {
		entry = strings.TrimSpace(entry)
		if entry == "" || strings.ContainsAny(entry, "\r\n") {
			continue
		}
		key := strings.ToLower(entry)
		if seenFakeIPFilter[key] {
			continue
		}
		seenFakeIPFilter[key] = true
		cleanFakeIPFilter = append(cleanFakeIPFilter, entry)
	}
	s.FakeIPFilter = cleanFakeIPFilter

	if s.UIPort <= 0 || s.UIPort > 65535 {
		s.UIPort = d.UIPort
	}

	defaultUpstreamID := s.Upstreams[0].ID
	cleanFolders := make([]FolderRule, 0, len(s.Folders))
	seenFolders := make(map[string]bool)
	for _, f := range s.Folders {
		p := NormalizeRulePath(f.Path)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if IsRegexRule(p) {
			key = p
		}
		if seenFolders[key] {
			continue
		}
		seenFolders[key] = true
		upID := strings.TrimSpace(f.UpstreamID)
		if upID == "" || !seenIDs[upID] {
			upID = defaultUpstreamID
		}
		cleanFolders = append(cleanFolders, FolderRule{
			Path:       p,
			Enabled:    f.Enabled,
			UpstreamID: upID,
		})
	}
	s.Folders = cleanFolders
	return s
}

// ValidateSettings checks required fields before persisting or starting core.
func ValidateSettings(s Settings) error {
	if len(s.Upstreams) == 0 {
		return errors.New("至少需要配置一个上游代理策略")
	}
	seenNames := make(map[string]bool)
	for i, u := range s.Upstreams {
		name := strings.TrimSpace(u.Name)
		if name == "" {
			return fmt.Errorf("第 %d 个代理策略名称不能为空", i+1)
		}
		if strings.ContainsAny(name, ",\r\n") {
			return fmt.Errorf("策略名称 %q 不能包含逗号或换行符", name)
		}
		lowerName := strings.ToLower(name)
		if reservedPolicyNames[lowerName] {
			return fmt.Errorf("策略名称 %q 是 Mihomo 保留关键字，请换一个名称", name)
		}
		if seenNames[lowerName] {
			return fmt.Errorf("策略名称 %q 重复，请保证每个策略名称唯一", name)
		}
		seenNames[lowerName] = true

		if u.Type != "socks5" && u.Type != "http" {
			return fmt.Errorf("策略 %q 的协议必须是 socks5 或 http", name)
		}
		if strings.TrimSpace(u.Server) == "" {
			return fmt.Errorf("策略 %q 的服务器地址不能为空", name)
		}
		if u.Port <= 0 || u.Port > 65535 {
			return fmt.Errorf("策略 %q 的端口必须在 1-65535 之间", name)
		}
	}
	for _, f := range s.Folders {
		if IsRegexRule(f.Path) {
			if err := ValidateRegexRule(f.Path); err != nil {
				return fmt.Errorf("正则规则 %q 无效: %w", f.Path, err)
			}
		}
	}
	return nil
}

// LoadSettings reads settings.json, returning defaults if it does not exist.
func LoadSettings(path string) (Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return DefaultSettings(), nil
		}
		return DefaultSettings(), err
	}
	var s Settings
	if err := json.Unmarshal(data, &s); err != nil {
		return DefaultSettings(), fmt.Errorf("解析配置文件失败: %w", err)
	}
	return NormalizeSettings(s), nil
}

// SaveSettings writes settings.json atomically.
func SaveSettings(path string, s Settings) error {
	s = NormalizeSettings(s)
	if err := ValidateSettings(s); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// NormalizeFolderPath cleans a Windows path and strips trailing separators.
func NormalizeFolderPath(folder string) string {
	p := strings.TrimSpace(folder)
	if p == "" {
		return ""
	}
	p = strings.Trim(p, `"`)
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = strings.ReplaceAll(p, "/", `\`)
	p = filepath.Clean(p)
	p = strings.TrimRight(p, `\/`)
	return p
}

// FolderToProcessPathRegex builds a case-insensitive RE2 regex matching any
// executable inside folder or its subdirectories, while avoiding commas and
// literal parentheses that would break Mihomo's rule / AND((...)) parser.
func FolderToProcessPathRegex(folder string) string {
	clean := NormalizeFolderPath(folder)
	if clean == "" {
		return ""
	}
	rawParts := strings.FieldsFunc(clean, func(r rune) bool {
		return r == '\\' || r == '/'
	})
	if len(rawParts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" {
			continue
		}
		q := regexp.QuoteMeta(seg)
		q = strings.ReplaceAll(q, `\(`, `\x28`)
		q = strings.ReplaceAll(q, `\)`, `\x29`)
		q = strings.ReplaceAll(q, `(`, `\x28`)
		q = strings.ReplaceAll(q, `)`, `\x29`)
		q = strings.ReplaceAll(q, `,`, `\x2c`)
		parts = append(parts, q)
	}
	if len(parts) == 0 {
		return ""
	}
	return `(?i)^` + strings.Join(parts, `[\\/]`) + `[\\/].+$`
}

// IsRegexRule returns true when raw uses the explicit "regex:" prefix.
func IsRegexRule(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "regex:")
}

// ExtractRegexBody returns the trimmed regex expression after the "regex:" prefix.
func ExtractRegexBody(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 6 {
		return ""
	}
	return strings.TrimSpace(s[6:])
}

// NormalizeRulePath preserves "regex:" rule bodies intact while cleaning file/folder/wildcard paths.
func NormalizeRulePath(raw string) string {
	if IsRegexRule(raw) {
		return "regex:" + ExtractRegexBody(raw)
	}
	return NormalizeFolderPath(raw)
}

// ValidateRegexRule verifies that a "regex:" rule is non-empty, comma-free, and valid RE2.
func ValidateRegexRule(raw string) error {
	body := ExtractRegexBody(raw)
	if body == "" {
		return errors.New("正则内容不能为空")
	}
	if strings.Contains(body, ",") {
		return errors.New("正则中不能包含英文逗号 ','（会破坏 Mihomo 规则语法，请改用 \\x2c）")
	}
	if _, err := regexp.Compile(body); err != nil {
		return err
	}
	return nil
}

// ClassifyRulePath determines how a rule string should be compiled and displayed.
func ClassifyRulePath(raw string) RuleKind {
	if IsRegexRule(raw) {
		return RuleKindRegex
	}
	clean := NormalizeFolderPath(raw)
	if clean == "" {
		return RuleKindFolder
	}
	hasSep := strings.ContainsAny(clean, `\/`)
	hasWild := strings.ContainsAny(clean, "*?")
	isExe := strings.EqualFold(filepath.Ext(clean), ".exe")

	if !hasSep && isExe {
		return RuleKindProcessName
	}
	if hasWild && isExe {
		return RuleKindWildcardExe
	}
	if hasWild {
		return RuleKindWildcardFolder
	}
	if isExe {
		return RuleKindExe
	}
	return RuleKindFolder
}

// IsExeRulePath returns true only when path targets a single exact .exe executable file.
func IsExeRulePath(path string) bool {
	return ClassifyRulePath(path) == RuleKindExe
}

func escapeLiteralSegment(lit string) string {
	q := regexp.QuoteMeta(lit)
	q = strings.ReplaceAll(q, `\(`, `\x28`)
	q = strings.ReplaceAll(q, `\)`, `\x29`)
	q = strings.ReplaceAll(q, `(`, `\x28`)
	q = strings.ReplaceAll(q, `)`, `\x29`)
	q = strings.ReplaceAll(q, `,`, `\x2c`)
	return q
}

func wildcardSegmentToRegex(seg string) string {
	var b strings.Builder
	litStart := 0
	flushLit := func(end int) {
		if end > litStart {
			b.WriteString(escapeLiteralSegment(seg[litStart:end]))
		}
	}
	for i := 0; i < len(seg); {
		switch seg[i] {
		case '*':
			flushLit(i)
			if i+1 < len(seg) && seg[i+1] == '*' {
				b.WriteString(".*")
				i += 2
			} else {
				b.WriteString(`[^\\/]*`)
				i++
			}
			litStart = i
		case '?':
			flushLit(i)
			b.WriteString(`[^\\/]`)
			i++
			litStart = i
		default:
			i++
		}
	}
	flushLit(len(seg))
	return b.String()
}

// WildcardToProcessPathRegex builds a case-insensitive RE2 regex from a path pattern
// supporting *, **, and ?. When isExe is true it anchors at end ($); otherwise it matches
// any executable under the matched directories ([\\/].+$).
func WildcardToProcessPathRegex(pattern string, isExe bool) string {
	clean := NormalizeFolderPath(pattern)
	if clean == "" {
		return ""
	}
	rawParts := strings.FieldsFunc(clean, func(r rune) bool {
		return r == '\\' || r == '/'
	})
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	if !isExe {
		for len(parts) > 0 && parts[len(parts)-1] == "**" {
			parts = parts[:len(parts)-1]
		}
	}
	if len(parts) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("(?i)^")
	afterGlobStar := false
	for i, seg := range parts {
		isLast := i == len(parts)-1
		if seg == "**" {
			if i == 0 {
				if isLast {
					b.WriteString(".*")
				} else {
					b.WriteString(`(?:.*[\\/])?`)
				}
			} else if isLast {
				b.WriteString(`[\\/].*`)
			} else {
				b.WriteString(`(?:[\\/].*)?[\\/]`)
			}
			afterGlobStar = true
			continue
		}
		if i > 0 && !afterGlobStar {
			b.WriteString(`[\\/]`)
		}
		b.WriteString(wildcardSegmentToRegex(seg))
		afterGlobStar = false
	}
	if isExe {
		b.WriteByte('$')
	} else {
		b.WriteString(`[\\/].+$`)
	}
	return b.String()
}

// ProcessNameToRegex builds a case-insensitive RE2 regex matching a process basename
// (optionally with wildcards such as tool-*.exe) at the end of a full path.
func ProcessNameToRegex(name string) string {
	clean := NormalizeFolderPath(name)
	if clean == "" {
		return ""
	}
	return `(?i)(?:^|[\\/])` + wildcardSegmentToRegex(clean) + `$`
}

// ExeToProcessPathRegex builds a case-insensitive RE2 regex matching a single
// executable file path exactly, while avoiding commas and literal parentheses
// that would break Mihomo's rule / AND((...)) parser.
func ExeToProcessPathRegex(exePath string) string {
	clean := NormalizeFolderPath(exePath)
	if clean == "" {
		return ""
	}
	rawParts := strings.FieldsFunc(clean, func(r rune) bool {
		return r == '\\' || r == '/'
	})
	if len(rawParts) == 0 {
		return ""
	}
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" {
			continue
		}
		parts = append(parts, escapeLiteralSegment(seg))
	}
	if len(parts) == 0 {
		return ""
	}
	return `(?i)^` + strings.Join(parts, `[\\/]`) + `$`
}

// RuleToMihomoClause converts a rule string into a Mihomo (ruleType, pattern, ok) tuple.
func RuleToMihomoClause(raw string) (string, string, bool) {
	norm := NormalizeRulePath(raw)
	if norm == "" {
		return "", "", false
	}
	switch ClassifyRulePath(norm) {
	case RuleKindFolder:
		rx := FolderToProcessPathRegex(norm)
		return "PROCESS-PATH-REGEX", rx, rx != ""
	case RuleKindExe:
		rx := ExeToProcessPathRegex(norm)
		return "PROCESS-PATH-REGEX", rx, rx != ""
	case RuleKindWildcardExe:
		rx := WildcardToProcessPathRegex(norm, true)
		return "PROCESS-PATH-REGEX", rx, rx != ""
	case RuleKindWildcardFolder:
		rx := WildcardToProcessPathRegex(norm, false)
		return "PROCESS-PATH-REGEX", rx, rx != ""
	case RuleKindProcessName:
		if !strings.ContainsAny(norm, "*?,()") {
			return "PROCESS-NAME", norm, true
		}
		rx := ProcessNameToRegex(norm)
		return "PROCESS-PATH-REGEX", rx, rx != ""
	case RuleKindRegex:
		if err := ValidateRegexRule(norm); err != nil {
			return "", "", false
		}
		return "PROCESS-PATH-REGEX", ExtractRegexBody(norm), true
	default:
		return "", "", false
	}
}

// RuleToProcessPathRegex returns a PROCESS-PATH-REGEX string for any rule kind.
func RuleToProcessPathRegex(path string) string {
	norm := NormalizeRulePath(path)
	switch ClassifyRulePath(norm) {
	case RuleKindExe:
		return ExeToProcessPathRegex(norm)
	case RuleKindWildcardExe:
		return WildcardToProcessPathRegex(norm, true)
	case RuleKindWildcardFolder:
		return WildcardToProcessPathRegex(norm, false)
	case RuleKindProcessName:
		return ProcessNameToRegex(norm)
	case RuleKindRegex:
		if ValidateRegexRule(norm) == nil {
			return ExtractRegexBody(norm)
		}
		return ""
	default:
		return FolderToProcessPathRegex(norm)
	}
}

// yamlSingleQuote wraps s in YAML single quotes, escaping internal single quotes.
func yamlSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// isPrivateOrLocalIPv4 returns true if ip is covered by default RFC1918/local excludes.
func isPrivateOrLocalIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	cidrs := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
	}
	for _, c := range cidrs {
		_, network, err := net.ParseCIDR(c)
		if err == nil && network.Contains(ip4) {
			return true
		}
	}
	return false
}

// GenerateMihomoYAML produces a minimal, self-contained multi-policy Mihomo configuration.
func GenerateMihomoYAML(s Settings, controllerAddr, dnsAddr, secret string) string {
	s = NormalizeSettings(s)
	dnsAddr = strings.TrimSpace(dnsAddr)
	if dnsAddr == "" {
		dnsAddr = "127.0.0.1:1053"
	}

	var b strings.Builder
	b.WriteString("# Auto-generated by mihomo-app-router. Edit via the local Web UI.\n")
	b.WriteString("mode: rule\n")
	b.WriteString("log-level: info\n")
	b.WriteString("ipv6: false\n")
	b.WriteString("allow-lan: false\n")
	b.WriteString("find-process-mode: always\n")
	b.WriteString("tcp-concurrent: true\n")
	fmt.Fprintf(&b, "external-controller: %s\n", yamlSingleQuote(controllerAddr))
	fmt.Fprintf(&b, "secret: %s\n\n", yamlSingleQuote(secret))

	b.WriteString("profile:\n")
	b.WriteString("  store-selected: false\n")
	b.WriteString("  store-fake-ip: true\n\n")

	b.WriteString("tun:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  stack: mixed\n")
	b.WriteString("  device: MihomoAppRouterTun\n")
	b.WriteString("  dns-hijack:\n")
	b.WriteString("    - 'any:53'\n")
	b.WriteString("    - 'tcp://any:53'\n")
	b.WriteString("  auto-route: true\n")
	b.WriteString("  auto-detect-interface: true\n")
	b.WriteString("  strict-route: false\n")
	b.WriteString("  route-exclude-address:\n")
	excludes := []string{
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"127.0.0.0/8",
		"169.254.0.0/16",
	}
	seenExcludes := make(map[string]bool)
	for _, ex := range excludes {
		seenExcludes[ex] = true
	}
	for _, u := range s.Upstreams {
		if ip := net.ParseIP(u.Server); ip != nil && ip.To4() != nil && !isPrivateOrLocalIPv4(ip) {
			cidr := ip.To4().String() + "/32"
			if !seenExcludes[cidr] {
				seenExcludes[cidr] = true
				excludes = append(excludes, cidr)
			}
		}
	}
	for _, ex := range excludes {
		fmt.Fprintf(&b, "    - %s\n", ex)
	}
	b.WriteString("\n")

	b.WriteString("sniffer:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  force-dns-mapping: true\n")
	b.WriteString("  parse-pure-ip: true\n")
	b.WriteString("  override-destination: true\n")
	b.WriteString("  sniff:\n")
	b.WriteString("    HTTP:\n")
	b.WriteString("      ports: [80, 8080-8880]\n")
	b.WriteString("      override-destination: true\n")
	b.WriteString("    TLS:\n")
	b.WriteString("      ports: [443, 8443]\n")
	b.WriteString("    QUIC:\n")
	b.WriteString("      ports: [443, 8443]\n")
	b.WriteString("  skip-domain:\n")
	b.WriteString("    - 'Mijia Cloud'\n")
	b.WriteString("    - '+.push.apple.com'\n\n")

	b.WriteString("dns:\n")
	b.WriteString("  enable: true\n")
	fmt.Fprintf(&b, "  listen: %s\n", dnsAddr)
	b.WriteString("  ipv6: false\n")
	b.WriteString("  enhanced-mode: fake-ip\n")
	b.WriteString("  fake-ip-range: 198.18.0.1/16\n")
	effectiveDNS := s.LocalDNS
	if len(effectiveDNS) == 0 {
		effectiveDNS = []string{"system"}
	}
	bootstrapDNS := make([]string, 0, len(s.LocalDNS))
	for _, ns := range s.LocalDNS {
		host := ns
		if h, _, err := net.SplitHostPort(ns); err == nil {
			host = h
		}
		if net.ParseIP(host) != nil {
			bootstrapDNS = append(bootstrapDNS, ns)
		}
	}
	if len(bootstrapDNS) == 0 {
		bootstrapDNS = []string{"223.5.5.5", "119.29.29.29"}
	}

	writeDNSList := func(key string, servers []string) {
		fmt.Fprintf(&b, "  %s:\n", key)
		for _, ns := range servers {
			fmt.Fprintf(&b, "    - %s\n", yamlSingleQuote(ns))
		}
	}
	writeDNSList("default-nameserver", bootstrapDNS)
	writeDNSList("nameserver", effectiveDNS)
	writeDNSList("direct-nameserver", effectiveDNS)
	writeDNSList("proxy-server-nameserver", effectiveDNS)
	b.WriteString("  fake-ip-filter:\n")
	fakeIPFilters := BuiltinFakeIPFilters()
	seenFilter := make(map[string]bool, len(fakeIPFilters)+len(s.FakeIPFilter))
	for _, f := range fakeIPFilters {
		seenFilter[strings.ToLower(f)] = true
		fmt.Fprintf(&b, "    - %s\n", yamlSingleQuote(f))
	}
	for _, f := range s.FakeIPFilter {
		key := strings.ToLower(f)
		if seenFilter[key] {
			continue
		}
		seenFilter[key] = true
		fmt.Fprintf(&b, "    - %s\n", yamlSingleQuote(f))
	}
	b.WriteString("\n")

	b.WriteString("proxies:\n")
	for _, u := range s.Upstreams {
		fmt.Fprintf(&b, "  - name: %s\n", yamlSingleQuote(u.Name))
		fmt.Fprintf(&b, "    type: %s\n", u.Type)
		fmt.Fprintf(&b, "    server: %s\n", yamlSingleQuote(u.Server))
		fmt.Fprintf(&b, "    port: %d\n", u.Port)
		if u.Type == "socks5" {
			fmt.Fprintf(&b, "    udp: %t\n", u.UDP)
		}
		if u.Username != "" {
			fmt.Fprintf(&b, "    username: %s\n", yamlSingleQuote(u.Username))
		}
		if u.Password != "" {
			fmt.Fprintf(&b, "    password: %s\n", yamlSingleQuote(u.Password))
		}
	}
	b.WriteString("\n")

	b.WriteString("rules:\n")
	fixedDirect := []string{
		"PROCESS-NAME,mihomo.exe,DIRECT",
		"PROCESS-NAME,mihomo-app-router.exe,DIRECT",
		"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
		"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
		"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve",
		"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
		"IP-CIDR,169.254.0.0/16,DIRECT,no-resolve",
		"IP-CIDR,224.0.0.0/4,DIRECT,no-resolve",
	}
	for _, r := range fixedDirect {
		fmt.Fprintf(&b, "  - %s\n", yamlSingleQuote(r))
	}

	rulePriority := func(k RuleKind) int {
		switch k {
		case RuleKindExe:
			return 0
		case RuleKindWildcardExe:
			return 1
		case RuleKindProcessName:
			return 2
		case RuleKindFolder:
			return 3
		case RuleKindWildcardFolder:
			return 4
		case RuleKindRegex:
			return 5
		default:
			return 6
		}
	}

	type resolvedFolder struct {
		normPath string
		kind     RuleKind
		priority int
		ruleType string
		pattern  string
		upstream UpstreamConfig
	}
	resolved := make([]resolvedFolder, 0, len(s.Folders))
	for _, f := range s.Folders {
		if !f.Enabled {
			continue
		}
		norm := NormalizeRulePath(f.Path)
		ruleType, pattern, ok := RuleToMihomoClause(norm)
		if !ok {
			continue
		}
		kind := ClassifyRulePath(norm)
		up, ok := FindUpstream(s, f.UpstreamID)
		if !ok {
			up = s.Upstreams[0]
		}
		resolved = append(resolved, resolvedFolder{
			normPath: norm,
			kind:     kind,
			priority: rulePriority(kind),
			ruleType: ruleType,
			pattern:  pattern,
			upstream: up,
		})
	}

	// Priority: exact exe > wildcard exe > process name > folder (deeper first) > wildcard folder (deeper first) > regex (user order).
	sort.SliceStable(resolved, func(i, j int) bool {
		if resolved[i].priority != resolved[j].priority {
			return resolved[i].priority < resolved[j].priority
		}
		if resolved[i].kind == RuleKindFolder || resolved[i].kind == RuleKindWildcardFolder {
			return len(resolved[i].normPath) > len(resolved[j].normPath)
		}
		return false
	})

	for _, rf := range resolved {
		if rf.upstream.BlockQUIC {
			quicRule := fmt.Sprintf("AND,((NETWORK,udp),(DST-PORT,443),(%s,%s)),REJECT", rf.ruleType, rf.pattern)
			fmt.Fprintf(&b, "  - %s\n", yamlSingleQuote(quicRule))
		}
		rule := fmt.Sprintf("%s,%s,%s", rf.ruleType, rf.pattern, rf.upstream.Name)
		fmt.Fprintf(&b, "  - %s\n", yamlSingleQuote(rule))
	}

	b.WriteString("  - 'MATCH,DIRECT'\n")
	return b.String()
}

func splitPathSegments(clean string) []string {
	rawParts := strings.FieldsFunc(clean, func(r rune) bool {
		return r == '\\' || r == '/'
	})
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg != "" {
			parts = append(parts, seg)
		}
	}
	return parts
}

func sortStringsCaseInsensitive(items []string) {
	sort.Slice(items, func(i, j int) bool {
		li := strings.ToLower(items[i])
		lj := strings.ToLower(items[j])
		if li != lj {
			return li < lj
		}
		return items[i] < items[j]
	})
}

func inspectWildcardRuleDetail(norm string, kind RuleKind, maxExes int) RuleExeDetails {
	isExe := kind == RuleKindWildcardExe
	detail := RuleExeDetails{
		Path:  norm,
		Kind:  kind,
		Valid: true,
		Exes:  []string{},
	}
	parts := splitPathSegments(norm)
	if !isExe {
		for len(parts) > 0 && parts[len(parts)-1] == "**" {
			parts = parts[:len(parts)-1]
		}
	}
	if len(parts) == 0 {
		return detail
	}

	prefixLen := 0
	hasGlobStar := false
	for _, seg := range parts {
		if seg == "**" {
			hasGlobStar = true
		}
	}
	for prefixLen < len(parts) && !strings.ContainsAny(parts[prefixLen], "*?") {
		prefixLen++
	}
	if prefixLen == 0 {
		return detail
	}

	baseDir := strings.Join(parts[:prefixLen], `\`)
	if prefixLen == 1 && strings.HasSuffix(parts[0], ":") {
		baseDir += `\`
	}
	info, err := os.Stat(baseDir)
	if err != nil || !info.IsDir() {
		return detail
	}

	exactRe, err := regexp.Compile(WildcardToProcessPathRegex(norm, true))
	if err != nil {
		detail.Valid = false
		detail.Error = err.Error()
		return detail
	}
	var folderFilesRe *regexp.Regexp
	if !isExe {
		folderFilesRe, err = regexp.Compile(WildcardToProcessPathRegex(norm, false))
		if err != nil {
			detail.Valid = false
			detail.Error = err.Error()
			return detail
		}
	}

	var segRes []*regexp.Regexp
	if !hasGlobStar {
		segRes = make([]*regexp.Regexp, len(parts))
		for i, seg := range parts {
			re, compErr := regexp.Compile("(?i)^" + wildcardSegmentToRegex(seg) + "$")
			if compErr != nil {
				hasGlobStar = true
				break
			}
			segRes[i] = re
		}
	}

	const maxVisited = 5000
	const maxMatchedDirs = 50
	visited := 0
	stopWalk := errors.New("limit reached")
	baseNorm := strings.TrimRight(baseDir, `\/`)

	_ = filepath.WalkDir(baseDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > maxVisited {
			detail.Truncated = true
			return stopWalk
		}

		if p == baseDir || p == baseNorm {
			return nil
		}

		rel, relErr := filepath.Rel(baseDir, p)
		if relErr != nil {
			return nil
		}
		relParts := splitPathSegments(rel)

		if d.IsDir() {
			if !hasGlobStar && len(relParts) > 0 {
				depthIdx := prefixLen + len(relParts) - 1
				if isExe && depthIdx >= len(parts)-1 {
					return filepath.SkipDir
				}
				if depthIdx < len(parts) && !segRes[depthIdx].MatchString(relParts[len(relParts)-1]) {
					return filepath.SkipDir
				}
			}
			if !isExe && exactRe.MatchString(p) {
				detail.MatchCount++
				if maxExes > 0 && len(detail.MatchedDirs) < maxMatchedDirs {
					detail.MatchedDirs = append(detail.MatchedDirs, p)
				}
			}
			return nil
		}

		if isExe {
			if exactRe.MatchString(p) {
				detail.MatchCount++
				detail.ExeCount++
				if maxExes > 0 && len(detail.Exes) < maxExes {
					detail.Exes = append(detail.Exes, p)
				}
			}
			return nil
		}

		if strings.EqualFold(filepath.Ext(d.Name()), ".exe") && folderFilesRe.MatchString(p) {
			detail.ExeCount++
			if maxExes > 0 && len(detail.Exes) < maxExes {
				detail.Exes = append(detail.Exes, p)
			}
		}
		return nil
	})

	if maxExes > 0 && detail.ExeCount > len(detail.Exes) {
		detail.Truncated = true
	}
	if len(detail.Exes) > 1 {
		sortStringsCaseInsensitive(detail.Exes)
	}
	if len(detail.MatchedDirs) > 1 {
		sortStringsCaseInsensitive(detail.MatchedDirs)
	}
	detail.Exists = detail.MatchCount > 0
	return detail
}

func inspectWildcardRule(norm string, kind RuleKind) FolderStat {
	d := inspectWildcardRuleDetail(norm, kind, 0)
	return FolderStat{
		Path:       d.Path,
		Kind:       d.Kind,
		Exists:     d.Exists,
		IsFile:     kind == RuleKindWildcardExe,
		MatchCount: d.MatchCount,
		ExeCount:   d.ExeCount,
		Truncated:  d.Truncated,
		Valid:      d.Valid,
		Error:      d.Error,
	}
}

// InspectRuleExes lists matched executable paths for a folder, single .exe, wildcard, process name, or regex rule.
func InspectRuleExes(raw string, maxExes int) RuleExeDetails {
	if maxExes <= 0 {
		maxExes = 300
	}
	norm := NormalizeRulePath(raw)
	kind := ClassifyRulePath(norm)
	detail := RuleExeDetails{
		Path:  norm,
		Kind:  kind,
		Valid: true,
		Exes:  []string{},
	}

	switch kind {
	case RuleKindRegex:
		if err := ValidateRegexRule(norm); err != nil {
			detail.Valid = false
			detail.Error = err.Error()
			return detail
		}
		detail.Exists = true
		return detail
	case RuleKindProcessName:
		detail.Exists = true
		return detail
	case RuleKindExe:
		info, err := os.Stat(norm)
		if err == nil && !info.IsDir() {
			detail.Exists = true
			detail.ExeCount = 1
			detail.Exes = []string{norm}
		}
		return detail
	case RuleKindWildcardExe, RuleKindWildcardFolder:
		return inspectWildcardRuleDetail(norm, kind, maxExes)
	}

	info, err := os.Stat(norm)
	if err != nil || !info.IsDir() {
		return detail
	}
	detail.Exists = true

	const maxVisited = 5000
	visited := 0
	stopWalk := errors.New("limit reached")
	_ = filepath.WalkDir(norm, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > maxVisited {
			detail.Truncated = true
			return stopWalk
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".exe") {
			detail.ExeCount++
			if len(detail.Exes) < maxExes {
				detail.Exes = append(detail.Exes, p)
			}
		}
		return nil
	})
	if detail.ExeCount > len(detail.Exes) {
		detail.Truncated = true
	}
	if len(detail.Exes) > 1 {
		sortStringsCaseInsensitive(detail.Exes)
	}
	return detail
}

// InspectFolder checks whether a folder, single .exe, wildcard, process name, or regex rule is valid and matches local paths.
func InspectFolder(folder string) FolderStat {
	norm := NormalizeRulePath(folder)
	kind := ClassifyRulePath(norm)
	stat := FolderStat{Path: norm, Kind: kind, Valid: true}

	switch kind {
	case RuleKindRegex:
		if err := ValidateRegexRule(norm); err != nil {
			stat.Valid = false
			stat.Exists = false
			stat.Error = err.Error()
			return stat
		}
		stat.Exists = true
		return stat
	case RuleKindProcessName:
		stat.IsFile = true
		stat.Exists = true
		return stat
	case RuleKindExe:
		stat.IsFile = true
		info, err := os.Stat(norm)
		if err == nil && !info.IsDir() {
			stat.Exists = true
			stat.ExeCount = 1
		}
		return stat
	case RuleKindWildcardExe, RuleKindWildcardFolder:
		return inspectWildcardRule(norm, kind)
	}

	info, err := os.Stat(norm)
	if err != nil || !info.IsDir() {
		return stat
	}
	stat.Exists = true

	const maxVisited = 5000
	visited := 0
	stopWalk := errors.New("limit reached")
	_ = filepath.WalkDir(norm, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		visited++
		if visited > maxVisited {
			stat.Truncated = true
			return stopWalk
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".exe") {
			stat.ExeCount++
		}
		return nil
	})
	return stat
}

// InspectFolders returns stats for every folder rule.
func InspectFolders(folders []FolderRule) []FolderStat {
	out := make([]FolderStat, 0, len(folders))
	for _, f := range folders {
		out = append(out, InspectFolder(f.Path))
	}
	return out
}

// HasEnabledFolder returns true if at least one rule is enabled.
func HasEnabledFolder(s Settings) bool {
	for _, f := range s.Folders {
		if f.Enabled && NormalizeRulePath(f.Path) != "" {
			return true
		}
	}
	return false
}
