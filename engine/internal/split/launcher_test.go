package split

import (
	"path/filepath"
	"strings"
	"testing"
)

func testEndpoint() ProxyEndpoint {
	return ProxyEndpoint{HTTPAddress: "127.0.0.1:10801", SOCKSAddress: "127.0.0.1:10800"}
}

func TestBuildLaunchChromiumInjectsProxyAndBlocksLocalDNS(t *testing.T) {
	rule := AppRule{
		ID:             "chrome",
		Name:           "查资料浏览器",
		Path:           `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		Kind:           AppChromium,
		IsolateProfile: true,
		Args:           []string{"--new-window"},
	}
	profileRoot := filepath.Join("C:", "data", "profiles")
	spec, err := BuildLaunch(rule, testEndpoint(), profileRoot)
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	joined := strings.Join(spec.Args, "\n")
	for _, want := range []string{
		"--proxy-server=http://127.0.0.1:10801",
		"--proxy-bypass-list=localhost;127.0.0.1;[::1]",
		"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE localhost",
		"--disable-quic",
		"--disable-features=DnsOverHttps",
		"--user-data-dir=" + filepath.Join(profileRoot, "chrome"),
		"--new-window",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("chromium args missing %q in:\n%s", want, joined)
		}
	}
	if spec.ProxyURL != "http://127.0.0.1:10801" {
		t.Errorf("unexpected proxy url: %s", spec.ProxyURL)
	}
	if len(spec.Env) != 0 {
		t.Errorf("chromium launch should not rely on environment: %v", spec.Env)
	}
	if !strings.Contains(spec.Summary, "--proxy-server=http://127.0.0.1:10801") {
		t.Errorf("summary missing proxy flag: %s", spec.Summary)
	}
}

func TestBuildLaunchChromiumWithoutProfileIsolation(t *testing.T) {
	rule := AppRule{ID: "edge", Path: `C:\msedge.exe`, Kind: AppChromium, Bypass: []string{"*.internal.example"}}
	spec, err := BuildLaunch(rule, testEndpoint(), `C:\data\profiles`)
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	joined := strings.Join(spec.Args, "\n")
	if strings.Contains(joined, "--user-data-dir=") {
		t.Errorf("isolated profile flag must be omitted: %s", joined)
	}
	if !strings.Contains(joined, "--proxy-bypass-list=localhost;127.0.0.1;[::1];*.internal.example") {
		t.Errorf("custom bypass not appended: %s", joined)
	}
}

func TestBuildLaunchEnvTool(t *testing.T) {
	rule := AppRule{ID: "git", Path: `C:\Program Files\Git\cmd\git.exe`, Kind: AppEnv, Args: []string{"clone", "https://example.com/a.git"}}
	spec, err := BuildLaunch(rule, testEndpoint(), "")
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	want := map[string]string{
		"HTTP_PROXY":  "http://127.0.0.1:10801",
		"HTTPS_PROXY": "http://127.0.0.1:10801",
		"ALL_PROXY":   "http://127.0.0.1:10801",
		"http_proxy":  "http://127.0.0.1:10801",
		"NO_PROXY":    "localhost,127.0.0.1,[::1]",
	}
	for key, value := range want {
		if spec.Env[key] != value {
			t.Errorf("env %s = %q, want %q", key, spec.Env[key], value)
		}
	}
	if strings.Join(spec.Args, " ") != "clone https://example.com/a.git" {
		t.Errorf("env tool args must not be rewritten: %v", spec.Args)
	}
}

func TestBuildLaunchElectronGetsFlagsAndEnv(t *testing.T) {
	rule := AppRule{ID: "cursor", Path: `C:\cursor.exe`, Kind: AppElectron, Env: map[string]string{"CUSTOM": "1"}}
	spec, err := BuildLaunch(rule, testEndpoint(), `C:\profiles`)
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	if !strings.Contains(strings.Join(spec.Args, " "), "--proxy-server=http://127.0.0.1:10801") {
		t.Errorf("electron launch missing chromium flags: %v", spec.Args)
	}
	if spec.Env["HTTPS_PROXY"] != "http://127.0.0.1:10801" || spec.Env["CUSTOM"] != "1" {
		t.Errorf("electron launch env mismatch: %v", spec.Env)
	}
}

func TestBuildLaunchCustomKeepsArgsAndOptionalEnv(t *testing.T) {
	plain := AppRule{ID: "tool", Path: `C:\tool.exe`, Kind: AppCustom, Args: []string{"--x"}}
	spec, err := BuildLaunch(plain, testEndpoint(), "")
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	if len(spec.Env) != 0 || len(spec.Args) != 1 || spec.Args[0] != "--x" {
		t.Errorf("custom rule without env must stay untouched: %+v", spec)
	}
	withEnv := plain
	withEnv.Env = map[string]string{"HTTP_PROXY": "http://custom:1"}
	spec, err = BuildLaunch(withEnv, testEndpoint(), "")
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	if spec.Env["HTTP_PROXY"] != "http://custom:1" || spec.Env["HTTPS_PROXY"] != "http://127.0.0.1:10801" {
		t.Errorf("rule env should override generated env: %v", spec.Env)
	}
}

func TestBuildLaunchRejectsNonLoopbackProxy(t *testing.T) {
	rule := AppRule{ID: "chrome", Path: `C:\chrome.exe`, Kind: AppChromium}
	for _, address := range []string{"192.168.1.10:10801", "proxy.example.com:8080", "127.0.0.1"} {
		if _, err := BuildLaunch(rule, ProxyEndpoint{HTTPAddress: address}, ""); err == nil {
			t.Errorf("endpoint %q must be rejected", address)
		}
	}
}

func TestDetectKindReusesNormalization(t *testing.T) {
	rule := AppRule{Path: `C:\Program Files\Google\Chrome\Application\chrome.exe`}
	spec, err := BuildLaunch(rule, testEndpoint(), "")
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	if spec.Kind != AppChromium || spec.AppID != "app-1" || spec.Name != "chrome.exe" {
		t.Errorf("rule was not normalized before building: %+v", spec)
	}
}
