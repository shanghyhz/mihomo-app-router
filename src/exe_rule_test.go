package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

func TestExeToProcessPathRegex(t *testing.T) {
	cases := []struct {
		name        string
		exePath     string
		shouldMatch []string
		shouldMiss  []string
	}{
		{
			name:    "simple exe",
			exePath: `D:\Apps\SampleApp\Sample.exe`,
			shouldMatch: []string{
				`D:\Apps\SampleApp\Sample.exe`,
				`d:\apps\sampleapp\sample.exe`,
				`D:/Apps/SampleApp/Sample.EXE`,
			},
			shouldMiss: []string{
				`D:\Apps\SampleApp\Sample.exe.bak`,
				`D:\Apps\SampleApp\Sample2.exe`,
				`D:\Apps\SampleApp\SampleXexe`,
				`D:\Apps\SampleApp\sub\Sample.exe`,
				`D:\Apps\SampleApp`,
			},
		},
		{
			name:    "spaces parens comma",
			exePath: `C:\Program Files (x86)\My, App.v1\tool.exe`,
			shouldMatch: []string{
				`C:\Program Files (x86)\My, App.v1\tool.exe`,
				`c:/program files (x86)/my, app.v1/tool.exe`,
			},
			shouldMiss: []string{
				`C:\Program Files (x86)\My, App.v1\helper.exe`,
				`C:\Program Files (x86)\My, App.v1\toolXexe`,
				`C:\Program Files (x86)\Other\tool.exe`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rxStr := ExeToProcessPathRegex(tc.exePath)
			if !strings.HasSuffix(rxStr, "$") {
				t.Fatalf("expected exact-match regex ending in $, got %s", rxStr)
			}
			if strings.Contains(strings.TrimPrefix(rxStr, "(?i)"), "(") || strings.Contains(strings.TrimPrefix(rxStr, "(?i)"), ")") {
				t.Fatalf("regex contains raw parens that break AND rule parser: %s", rxStr)
			}
			if strings.Contains(rxStr, ",") {
				t.Fatalf("regex contains raw comma that breaks Mihomo rule parser: %s", rxStr)
			}
			re, err := regexp.Compile(rxStr)
			if err != nil {
				t.Fatalf("invalid regex %q: %v", rxStr, err)
			}
			for _, m := range tc.shouldMatch {
				if !re.MatchString(m) {
					t.Errorf("expected %q to match %q", m, rxStr)
				}
			}
			for _, m := range tc.shouldMiss {
				if re.MatchString(m) {
					t.Errorf("expected %q NOT to match %q", m, rxStr)
				}
			}
		})
	}
}

func TestSingleExeRuleYAMLAndPriority(t *testing.T) {
	s := Settings{
		Upstreams: []UpstreamConfig{
			{ID: "p1", Name: "Proxy-A", Type: "socks5", Server: "127.0.0.1", Port: 1080, UDP: true, BlockQUIC: false},
			{ID: "p2", Name: "Proxy-B", Type: "socks5", Server: "127.0.0.1", Port: 1081, UDP: true, BlockQUIC: true},
		},
		Folders: []FolderRule{
			{Path: `D:\Apps\Suite`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\Suite\Client.exe`, Enabled: true, UpstreamID: "p2"},
		},
		UIPort: 17891,
	}

	yml := GenerateMihomoYAML(s, "127.0.0.1:19090", "127.0.0.1:1053", "secret")
	exeRx := ExeToProcessPathRegex(`D:\Apps\Suite\Client.exe`)
	folderRx := FolderToProcessPathRegex(`D:\Apps\Suite`)

	wantExeQUIC := "AND,((NETWORK,udp),(DST-PORT,443),(PROCESS-PATH-REGEX," + exeRx + ")),REJECT"
	wantExeRule := "PROCESS-PATH-REGEX," + exeRx + ",Proxy-B"
	wantFolderRule := "PROCESS-PATH-REGEX," + folderRx + ",Proxy-A"

	idxExeQUIC := strings.Index(yml, wantExeQUIC)
	idxExeRule := strings.Index(yml, wantExeRule)
	idxFolderRule := strings.Index(yml, wantFolderRule)

	if idxExeQUIC < 0 {
		t.Fatalf("missing single exe QUIC rule %q in:\n%s", wantExeQUIC, yml)
	}
	if idxExeRule < 0 {
		t.Fatalf("missing single exe rule %q in:\n%s", wantExeRule, yml)
	}
	if idxFolderRule < 0 {
		t.Fatalf("missing folder rule %q in:\n%s", wantFolderRule, yml)
	}
	if !(idxExeQUIC < idxExeRule && idxExeRule < idxFolderRule) {
		t.Fatalf("expected single exe rules ahead of parent folder rule (quic=%d exe=%d folder=%d):\n%s",
			idxExeQUIC, idxExeRule, idxFolderRule, yml)
	}
}

func TestInspectSingleExeFile(t *testing.T) {
	tmp := t.TempDir()
	existing := filepath.Join(tmp, "sample.exe")
	if err := os.WriteFile(existing, []byte("stub"), 0600); err != nil {
		t.Fatal(err)
	}
	st := InspectFolder(existing)
	if !st.IsFile || !st.Exists || st.ExeCount != 1 {
		t.Fatalf("unexpected existing exe stat: %+v", st)
	}

	missing := filepath.Join(tmp, "missing.exe")
	stMissing := InspectFolder(missing)
	if !stMissing.IsFile || stMissing.Exists || stMissing.ExeCount != 0 {
		t.Fatalf("unexpected missing exe stat: %+v", stMissing)
	}
}

func TestPickFileEndpointMethodAndCSRF(t *testing.T) {
	tmp := t.TempDir()
	core := NewCoreManager(tmp, nil)
	ws := NewWebServer(tmp, filepath.Join(tmp, "settings.json"), DefaultSettings(), core)
	h := ws.Handler()

	// GET should be rejected with 405
	getReq := httptest.NewRequest(http.MethodGet, "/api/pick-file", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, getReq)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/pick-file code = %d, want 405", rec.Code)
	}

	// Cross-origin POST should be rejected with 403
	badReq := httptest.NewRequest(http.MethodPost, "/api/pick-file", bytes.NewBufferString(`{}`))
	badReq.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/pick-file code = %d, want 403", rec.Code)
	}
}

func TestComDlgFilterSpecSize(t *testing.T) {
	want := 2 * unsafe.Sizeof(uintptr(0))
	got := unsafe.Sizeof(comDlgFilterSpec{})
	if got != want {
		t.Fatalf("comDlgFilterSpec size = %d, want %d", got, want)
	}
}

func TestWildcardFolderAndExeRegex(t *testing.T) {
	cases := []struct {
		name        string
		pattern     string
		isExe       bool
		shouldMatch []string
		shouldMiss  []string
	}{
		{
			name:    "versioned folder",
			pattern: `C:\Users\Demo\AppData\Local\SampleApp\app-*`,
			isExe:   false,
			shouldMatch: []string{
				`C:\Users\Demo\AppData\Local\SampleApp\app-1.0.9163\SampleApp.exe`,
				`c:/users/demo/appdata/local/sampleapp/app-2.3.4/bin/helper.exe`,
			},
			shouldMiss: []string{
				`C:\Users\Demo\AppData\Local\SampleApp\other-1.0\SampleApp.exe`,
				`C:\Users\Demo\AppData\Local\SampleApp\app-1.0.9163`,
			},
		},
		{
			name:    "versioned exe",
			pattern: `C:\Users\Demo\AppData\Local\SampleApp\app-*\SampleApp.exe`,
			isExe:   true,
			shouldMatch: []string{
				`C:\Users\Demo\AppData\Local\SampleApp\app-1.0.9163\SampleApp.exe`,
				`C:\Users\Demo\AppData\Local\SampleApp\app-9.9.0\sampleapp.exe`,
			},
			shouldMiss: []string{
				`C:\Users\Demo\AppData\Local\SampleApp\app-1.0.9163\helper.exe`,
				`C:\Users\Demo\AppData\Local\SampleApp\app-1.0.9163\sub\SampleApp.exe`,
			},
		},
		{
			name:    "multi-level globstar",
			pattern: `D:\Apps\**\Launcher.exe`,
			isExe:   true,
			shouldMatch: []string{
				`D:\Apps\Launcher.exe`,
				`D:\Apps\Suite\Launcher.exe`,
				`D:\Apps\Suite\v2\bin\Launcher.exe`,
			},
			shouldMiss: []string{
				`D:\Apps2\Launcher.exe`,
				`D:\Apps\Suite\Other.exe`,
			},
		},
		{
			name:    "single char question mark with spaces parens comma",
			pattern: `C:\Program Files (x86)\My, App\v?\run.exe`,
			isExe:   true,
			shouldMatch: []string{
				`C:\Program Files (x86)\My, App\v1\run.exe`,
				`c:/program files (x86)/my, app/v2/run.exe`,
			},
			shouldMiss: []string{
				`C:\Program Files (x86)\My, App\v10\run.exe`,
				`C:\Program Files (x86)\My, App\v\run.exe`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rxStr := WildcardToProcessPathRegex(tc.pattern, tc.isExe)
			if strings.Contains(rxStr, ",") {
				t.Fatalf("regex contains raw comma: %s", rxStr)
			}
			re, err := regexp.Compile(rxStr)
			if err != nil {
				t.Fatalf("invalid regex %q: %v", rxStr, err)
			}
			for _, m := range tc.shouldMatch {
				if !re.MatchString(m) {
					t.Errorf("expected %q to match %q", m, rxStr)
				}
			}
			for _, m := range tc.shouldMiss {
				if re.MatchString(m) {
					t.Errorf("expected %q NOT to match %q", m, rxStr)
				}
			}
		})
	}
}

func TestProcessNameRulesYAML(t *testing.T) {
	s := Settings{
		Upstreams: []UpstreamConfig{
			{ID: "p1", Name: "Proxy-A", Type: "socks5", Server: "127.0.0.1", Port: 1080, UDP: true, BlockQUIC: true},
		},
		Folders: []FolderRule{
			{Path: "DemoApp.exe", Enabled: true, UpstreamID: "p1"},
			{Path: "tool-*.exe", Enabled: true, UpstreamID: "p1"},
		},
		UIPort: 17891,
	}

	if got := ClassifyRulePath("DemoApp.exe"); got != RuleKindProcessName {
		t.Fatalf("ClassifyRulePath(DemoApp.exe) = %q, want %q", got, RuleKindProcessName)
	}
	if got := ClassifyRulePath("tool-*.exe"); got != RuleKindProcessName {
		t.Fatalf("ClassifyRulePath(tool-*.exe) = %q, want %q", got, RuleKindProcessName)
	}

	rt, pat, ok := RuleToMihomoClause("DemoApp.exe")
	if !ok || rt != "PROCESS-NAME" || pat != "DemoApp.exe" {
		t.Fatalf("unexpected clause for DemoApp.exe: (%q, %q, %v)", rt, pat, ok)
	}
	rt2, pat2, ok2 := RuleToMihomoClause("tool-*.exe")
	if !ok2 || rt2 != "PROCESS-PATH-REGEX" {
		t.Fatalf("unexpected clause for tool-*.exe: (%q, %q, %v)", rt2, pat2, ok2)
	}
	re2, err := regexp.Compile(pat2)
	if err != nil {
		t.Fatalf("invalid wildcard process name regex %q: %v", pat2, err)
	}
	if !re2.MatchString(`D:\Any\tool-v2.exe`) || !re2.MatchString(`tool-1.exe`) || re2.MatchString(`D:\Any\other.exe`) {
		t.Fatalf("wildcard process name regex %q behaved unexpectedly", pat2)
	}

	yml := GenerateMihomoYAML(s, "127.0.0.1:19090", "127.0.0.1:1053", "secret")
	if !strings.Contains(yml, "'PROCESS-NAME,DemoApp.exe,Proxy-A'") {
		t.Fatalf("expected PROCESS-NAME rule in YAML:\n%s", yml)
	}
	if !strings.Contains(yml, "'AND,((NETWORK,udp),(DST-PORT,443),(PROCESS-NAME,DemoApp.exe)),REJECT'") {
		t.Fatalf("expected QUIC PROCESS-NAME rule in YAML:\n%s", yml)
	}
}

func TestRegexRuleValidationAndYAML(t *testing.T) {
	validRule := `regex:(?i)^D:[\\/]Apps[\\/]Tool-v\d+[\\/].+$`
	if err := ValidateRegexRule(validRule); err != nil {
		t.Fatalf("expected valid regex rule, got: %v", err)
	}
	if got := NormalizeRulePath(validRule); got != validRule {
		t.Fatalf("NormalizeRulePath altered regex rule: %q != %q", got, validRule)
	}
	if err := ValidateRegexRule(`regex:[unclosed`); err == nil {
		t.Fatal("expected invalid regex syntax to fail")
	}
	if err := ValidateRegexRule(`regex:^a,b$`); err == nil {
		t.Fatal("expected comma inside regex rule to fail")
	}
	if err := ValidateRegexRule(`regex:   `); err == nil {
		t.Fatal("expected empty regex body to fail")
	}

	badSettings := DefaultSettings()
	badSettings.Folders = []FolderRule{{Path: `regex:[broken`, Enabled: true, UpstreamID: "default"}}
	if err := ValidateSettings(badSettings); err == nil {
		t.Fatal("expected ValidateSettings to reject invalid regex rule")
	}

	goodSettings := DefaultSettings()
	goodSettings.Folders = []FolderRule{{Path: validRule, Enabled: true, UpstreamID: "default"}}
	yml := GenerateMihomoYAML(goodSettings, "127.0.0.1:19090", "127.0.0.1:1053", "secret")
	if !strings.Contains(yml, `PROCESS-PATH-REGEX,(?i)^D:[\\/]Apps[\\/]Tool-v\d+[\\/].+$,默认代理`) {
		t.Fatalf("expected regex rule in YAML:\n%s", yml)
	}
}

func TestRulePriorityOrder(t *testing.T) {
	s := Settings{
		Upstreams: []UpstreamConfig{
			{ID: "p1", Name: "Proxy-A", Type: "socks5", Server: "127.0.0.1", Port: 1080, UDP: true, BlockQUIC: false},
		},
		Folders: []FolderRule{
			{Path: `regex:(?i)custom-tail`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\app-*`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\Suite`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\Suite\Sub`, Enabled: true, UpstreamID: "p1"},
			{Path: `Demo.exe`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\app-*\Demo.exe`, Enabled: true, UpstreamID: "p1"},
			{Path: `D:\Apps\Suite\Exact.exe`, Enabled: true, UpstreamID: "p1"},
		},
		UIPort: 17891,
	}

	yml := GenerateMihomoYAML(s, "127.0.0.1:19090", "127.0.0.1:1053", "secret")
	ordered := []string{
		ExeToProcessPathRegex(`D:\Apps\Suite\Exact.exe`),
		WildcardToProcessPathRegex(`D:\Apps\app-*\Demo.exe`, true),
		"PROCESS-NAME,Demo.exe,Proxy-A",
		FolderToProcessPathRegex(`D:\Apps\Suite\Sub`),
		FolderToProcessPathRegex(`D:\Apps\Suite`),
		WildcardToProcessPathRegex(`D:\Apps\app-*`, false),
		`custom-tail`,
	}
	prev := -1
	for _, needle := range ordered {
		idx := strings.Index(yml, needle)
		if idx < 0 {
			t.Fatalf("missing rule %q in YAML:\n%s", needle, yml)
		}
		if idx <= prev {
			t.Fatalf("rule %q (idx=%d) out of order (prev=%d) in YAML:\n%s", needle, idx, prev, yml)
		}
		prev = idx
	}
}

func TestInspectWildcardRulesOnDisk(t *testing.T) {
	tmp := t.TempDir()
	v1 := filepath.Join(tmp, "app-1.0.1")
	v2 := filepath.Join(tmp, "app-1.0.2")
	other := filepath.Join(tmp, "other-dir")
	for _, d := range []string{v1, v2, other} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(v1, "Sample.exe"),
		filepath.Join(v1, "Helper.exe"),
		filepath.Join(v2, "Sample.exe"),
		filepath.Join(other, "Sample.exe"),
	} {
		if err := os.WriteFile(f, []byte("stub"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	stFolder := InspectFolder(filepath.Join(tmp, "app-*"))
	if stFolder.Kind != RuleKindWildcardFolder || !stFolder.Valid || !stFolder.Exists || stFolder.MatchCount != 2 || stFolder.ExeCount != 3 {
		t.Fatalf("unexpected wildcard folder stat: %+v", stFolder)
	}

	stExe := InspectFolder(filepath.Join(tmp, "app-*", "Sample.exe"))
	if stExe.Kind != RuleKindWildcardExe || !stExe.Valid || !stExe.Exists || !stExe.IsFile || stExe.MatchCount != 2 || stExe.ExeCount != 2 {
		t.Fatalf("unexpected wildcard exe stat: %+v", stExe)
	}

	stMiss := InspectFolder(filepath.Join(tmp, "nope-*", "Sample.exe"))
	if stMiss.Kind != RuleKindWildcardExe || !stMiss.Valid || stMiss.Exists || stMiss.MatchCount != 0 || stMiss.ExeCount != 0 {
		t.Fatalf("unexpected missing wildcard stat: %+v", stMiss)
	}

	stName := InspectFolder("Sample.exe")
	if stName.Kind != RuleKindProcessName || !stName.Valid || !stName.Exists || !stName.IsFile {
		t.Fatalf("unexpected process name stat: %+v", stName)
	}

	stRxOK := InspectFolder(`regex:(?i)app-\d+`)
	if stRxOK.Kind != RuleKindRegex || !stRxOK.Valid || !stRxOK.Exists {
		t.Fatalf("unexpected valid regex stat: %+v", stRxOK)
	}
	stRxBad := InspectFolder(`regex:[bad`)
	if stRxBad.Kind != RuleKindRegex || stRxBad.Valid || stRxBad.Exists || stRxBad.Error == "" {
		t.Fatalf("unexpected invalid regex stat: %+v", stRxBad)
	}
}

func TestCreateTopmostDialogOwner(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	owner := createTopmostDialogOwner()
	if owner == 0 {
		t.Fatal("createTopmostDialogOwner returned 0")
	}
	defer procDestroyWindow.Call(owner)

	procGetWindowLongW := user32.NewProc("GetWindowLongW")
	const gwlExStyle = ^uintptr(19) // -20
	got, _, _ := procGetWindowLongW.Call(owner, gwlExStyle)
	wantMask := uintptr(wsExTopmost | wsExToolWindow | wsExLayered | wsExTransparent)
	if got&wantMask != wantMask {
		t.Fatalf("owner exStyle = 0x%x, expected flags 0x%x to be set", got, wantMask)
	}
}

func TestFakeIPStoreAndCustomFilterYAML(t *testing.T) {
	s := DefaultSettings()
	s.FakeIPFilter = []string{
		" +.example.com ",
		"*.corp.local",
		"+.EXAMPLE.COM",
		"+.music.163.com",
		"bad\nline.example",
		"",
	}
	norm := NormalizeSettings(s)
	if len(norm.FakeIPFilter) != 3 {
		t.Fatalf("expected 3 normalized custom filters, got %v", norm.FakeIPFilter)
	}
	if norm.FakeIPFilter[0] != "+.example.com" || norm.FakeIPFilter[1] != "*.corp.local" || norm.FakeIPFilter[2] != "+.music.163.com" {
		t.Fatalf("unexpected normalized custom filters: %v", norm.FakeIPFilter)
	}

	yml := GenerateMihomoYAML(norm, "127.0.0.1:19090", "127.0.0.1:1053", "secret")
	if !strings.Contains(yml, "store-fake-ip: true") {
		t.Fatalf("expected store-fake-ip: true in YAML:\n%s", yml)
	}
	for _, want := range []string{
		"- '+.music.163.com'",
		"- '*.music.126.net'",
		"- '+.y.qq.com'",
		"- '+.example.com'",
		"- '*.corp.local'",
	} {
		if !strings.Contains(yml, want) {
			t.Fatalf("expected %s in YAML:\n%s", want, yml)
		}
	}
	if count := strings.Count(yml, "'+.music.163.com'"); count != 1 {
		t.Fatalf("expected '+.music.163.com' to appear once (deduped against built-in), got %d", count)
	}

	// Test POST /api/settings persists fake_ip_filter and GET /api/state exposes builtinFakeIPFilters.
	tmp := t.TempDir()
	settingsPath := filepath.Join(tmp, "settings.json")
	core := NewCoreManager(tmp, nil)
	ws := NewWebServer(tmp, settingsPath, DefaultSettings(), core)
	h := ws.Handler()

	body, err := json.Marshal(map[string]any{
		"settings": map[string]any{
			"upstreams":      DefaultSettings().Upstreams,
			"local_dns":      []string{},
			"fake_ip_filter": []string{"+.custom.test", "*.lan.test"},
			"ui_port":        17891,
			"folders":        []FolderRule{},
		},
		"apply": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	postReq := httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewReader(body))
	postReq.Header.Set("Content-Type", "application/json")
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/settings code = %d, body = %s", postRec.Code, postRec.Body.String())
	}

	loaded, err := LoadSettings(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.FakeIPFilter) != 2 || loaded.FakeIPFilter[0] != "+.custom.test" || loaded.FakeIPFilter[1] != "*.lan.test" {
		t.Fatalf("persisted FakeIPFilter mismatch: %v", loaded.FakeIPFilter)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/state", nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/state code = %d", getRec.Code)
	}
	var stResp struct {
		OK                   bool     `json:"ok"`
		BuiltinFakeIPFilters []string `json:"builtinFakeIPFilters"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &stResp); err != nil {
		t.Fatal(err)
	}
	if !stResp.OK || len(stResp.BuiltinFakeIPFilters) == 0 {
		t.Fatalf("expected non-empty builtinFakeIPFilters in /api/state: %+v", stResp)
	}
	found163 := false
	for _, f := range stResp.BuiltinFakeIPFilters {
		if f == "+.music.163.com" {
			found163 = true
			break
		}
	}
	if !found163 {
		t.Fatalf("expected +.music.163.com in builtinFakeIPFilters: %v", stResp.BuiltinFakeIPFilters)
	}
}

func TestFlushDNSCacheNoPanic(t *testing.T) {
	_ = FlushDNSCache()
}

func TestInspectRuleExesAndAPI(t *testing.T) {
	tmp := t.TempDir()
	v1 := filepath.Join(tmp, "app-1.0")
	v2 := filepath.Join(tmp, "app-2.0")
	for _, d := range []string{v1, v2} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	files := []string{
		filepath.Join(v1, "Alpha.exe"),
		filepath.Join(v1, "Beta.exe"),
		filepath.Join(v2, "Alpha.exe"),
		filepath.Join(v2, "notes.txt"),
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("stub"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Regular folder
	dFolder := InspectRuleExes(v1, 10)
	if !dFolder.Exists || !dFolder.Valid || dFolder.ExeCount != 2 || len(dFolder.Exes) != 2 || dFolder.Truncated {
		t.Fatalf("unexpected folder detail: %+v", dFolder)
	}
	// Truncation check
	dTrunc := InspectRuleExes(v1, 1)
	if !dTrunc.Truncated || dTrunc.ExeCount != 2 || len(dTrunc.Exes) != 1 {
		t.Fatalf("expected truncated folder detail, got: %+v", dTrunc)
	}
	// Single exe
	single := filepath.Join(v1, "Alpha.exe")
	dExe := InspectRuleExes(single, 10)
	if dExe.Kind != RuleKindExe || !dExe.Exists || dExe.ExeCount != 1 || len(dExe.Exes) != 1 || dExe.Exes[0] != single {
		t.Fatalf("unexpected single exe detail: %+v", dExe)
	}
	// Wildcard folder
	dWildFolder := InspectRuleExes(filepath.Join(tmp, "app-*"), 10)
	if dWildFolder.Kind != RuleKindWildcardFolder || !dWildFolder.Exists || dWildFolder.MatchCount != 2 || dWildFolder.ExeCount != 3 || len(dWildFolder.Exes) != 3 || len(dWildFolder.MatchedDirs) != 2 {
		t.Fatalf("unexpected wildcard folder detail: %+v", dWildFolder)
	}
	// Wildcard exe
	dWildExe := InspectRuleExes(filepath.Join(tmp, "app-*", "Alpha.exe"), 10)
	if dWildExe.Kind != RuleKindWildcardExe || !dWildExe.Exists || dWildExe.MatchCount != 2 || dWildExe.ExeCount != 2 || len(dWildExe.Exes) != 2 {
		t.Fatalf("unexpected wildcard exe detail: %+v", dWildExe)
	}
	// Process name & regex
	dProc := InspectRuleExes("Alpha.exe", 10)
	if dProc.Kind != RuleKindProcessName || !dProc.Valid || dProc.Exes == nil {
		t.Fatalf("unexpected process name detail: %+v", dProc)
	}
	dRxBad := InspectRuleExes("regex:[bad", 10)
	if dRxBad.Kind != RuleKindRegex || dRxBad.Valid || dRxBad.Error == "" {
		t.Fatalf("unexpected bad regex detail: %+v", dRxBad)
	}

	// HTTP endpoint checks
	core := NewCoreManager(tmp, nil)
	ws := NewWebServer(tmp, filepath.Join(tmp, "settings.json"), DefaultSettings(), core)
	h := ws.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/inspect-rule", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/inspect-rule = %d, want 405", rec.Code)
	}

	badReq := httptest.NewRequest(http.MethodPost, "/api/inspect-rule", bytes.NewBufferString(`{"path":"C:\\"}`))
	badReq.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/inspect-rule = %d, want 403", rec.Code)
	}

	reqBody, _ := json.Marshal(map[string]string{"path": filepath.Join(tmp, "app-*")})
	okReq := httptest.NewRequest(http.MethodPost, "/api/inspect-rule", bytes.NewReader(reqBody))
	okReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, okReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/inspect-rule = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK     bool           `json:"ok"`
		Detail RuleExeDetails `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || len(resp.Detail.Exes) != 3 {
		t.Fatalf("unexpected inspect-rule response: err=%v resp=%+v", err, resp)
	}
}

func TestAutoStartTaskXMLAndAPI(t *testing.T) {
	exe := `C:\Program Files\My & App\mihomo-app-router.exe`
	dir := `C:\Program Files\My & App`
	sid := `S-1-5-21-123456-7890`

	xmlStr := buildAutoStartTaskXML(exe, dir, sid)
	mustContain := []string{
		`encoding="UTF-16"`,
		`My &amp; App\mihomo-app-router.exe`,
		`<Arguments>--no-browser</Arguments>`,
		`<RunLevel>HighestAvailable</RunLevel>`,
		`<DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>`,
		`<StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>`,
		`<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>`,
		`<UserId>S-1-5-21-123456-7890</UserId>`,
	}
	for _, want := range mustContain {
		if !strings.Contains(xmlStr, want) {
			t.Fatalf("task XML missing %q:\n%s", want, xmlStr)
		}
	}

	encoded := encodeUTF16LEWithBOM(xmlStr)
	if len(encoded) < 4 || encoded[0] != 0xFF || encoded[1] != 0xFE {
		t.Fatalf("expected UTF-16LE BOM, got %x", encoded[:min(4, len(encoded))])
	}
	decoded := decodeMaybeUTF16(encoded)
	if decoded != xmlStr {
		t.Fatalf("UTF-16 round-trip mismatch")
	}
	if !parseTaskSettingsEnabled(decoded) {
		t.Fatalf("expected parseTaskSettingsEnabled to return true")
	}
	disabledXML := strings.Replace(decoded, "<Enabled>true</Enabled>\r\n    <ExecutionTimeLimit>", "<Enabled>false</Enabled>\r\n    <ExecutionTimeLimit>", 1)
	if parseTaskSettingsEnabled(disabledXML) {
		t.Fatalf("expected parseTaskSettingsEnabled to return false for disabled task")
	}

	// HTTP endpoint checks (never invokes schtasks /Create or /Delete)
	tmp := t.TempDir()
	core := NewCoreManager(tmp, nil)
	ws := NewWebServer(tmp, filepath.Join(tmp, "settings.json"), DefaultSettings(), core)
	h := ws.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/autostart", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/autostart = %d, want 405", rec.Code)
	}

	badReq := httptest.NewRequest(http.MethodPost, "/api/autostart", bytes.NewBufferString(`{"enabled":true}`))
	badReq.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/autostart = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d", rec.Code)
	}
	var st map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if _, ok := st["autoStartOnBoot"]; !ok {
		t.Fatalf("GET /api/state missing autoStartOnBoot key: %s", rec.Body.String())
	}
}
