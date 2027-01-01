package split

import (
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func testConfig(t *testing.T) Config {
	t.Helper()
	cfg := Defaults()
	cfg.SOCKSPort = freePort(t)
	cfg.HTTPPort = freePort(t)
	cfg.Priority.Enabled = true
	cfg.Apps = []AppRule{{
		ID: "chrome", Name: "查资料浏览器", Path: `C:\Program Files\Google\Chrome\Application\chrome.exe`,
		Kind: AppChromium, IsolateProfile: true,
	}}
	return cfg
}

func TestServiceLifecycleAndPausePersistence(t *testing.T) {
	dir := t.TempDir()
	path := dir + string([]byte{92}) + "config.json"
	svc, err := NewService(path)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	cfg := testConfig(t)
	if _, err := svc.ApplyConfig(cfg); err != nil {
		t.Fatalf("ApplyConfig: %v", err)
	}
	if svc.Running() {
		t.Fatalf("service must not listen before Start")
	}
	endpoints, err := svc.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if endpoints.SOCKS == "" || endpoints.HTTP == "" {
		t.Fatalf("missing endpoints: %+v", endpoints)
	}
	if !svc.Running() {
		t.Fatalf("service should be running")
	}

	// A connection through the SOCKS listener must be refused politely when
	// no hotspot adapter is configured (kill switch, not a fallback).
	conn, code := socks5Handshake(t, endpoints.SOCKS, "example.test", 80, false)
	_ = conn.Close()
	if code != socksRepNetworkUnreach {
		t.Fatalf("expected kill-switch reply 0x03, got 0x%02x", code)
	}

	if _, err := svc.SetPaused(true); err != nil {
		t.Fatalf("SetPaused: %v", err)
	}
	// A fresh service instance must see the persisted pause flag.
	reloaded, err := NewService(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !reloaded.Config().Paused {
		t.Fatalf("pause state was not persisted")
	}

	// Changing ports restarts the listeners.
	cfg = svc.Config()
	newSocks, newHTTP := freePort(t), freePort(t)
	cfg.SOCKSPort, cfg.HTTPPort = newSocks, newHTTP
	if _, err := svc.ApplyConfig(cfg); err != nil {
		t.Fatalf("ApplyConfig with new ports: %v", err)
	}
	updated := svc.Endpoints()
	if !strings.HasSuffix(updated.SOCKS, ":"+itoa(newSocks)) || !strings.HasSuffix(updated.HTTP, ":"+itoa(newHTTP)) {
		t.Fatalf("listeners were not restarted on new ports: %+v", updated)
	}

	spec, err := svc.BuildLaunch("chrome")
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	if spec.ProxyURL != "http://127.0.0.1:"+itoa(newHTTP) {
		t.Fatalf("launch spec does not use the new HTTP port: %+v", spec)
	}
	if _, err := svc.BuildLaunch("missing"); err == nil {
		t.Fatalf("unknown app must fail")
	}

	svc.Stop()
	if svc.Running() {
		t.Fatalf("service should be stopped")
	}
}

func TestServiceStatusAndPriorityGuards(t *testing.T) {
	dir := t.TempDir()
	svc, err := NewService(dir + string([]byte{92}) + "config.json")
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	status := svc.Status()
	if status.Version != Version || status.ConfigPath == "" {
		t.Fatalf("unexpected status header: %+v", status)
	}
	if status.Hotspot.Found || status.Hotspot.Problem == "" {
		t.Fatalf("unconfigured hotspot should report a problem: %+v", status.Hotspot)
	}
	if status.PriorityPlanErr == "" {
		t.Fatalf("priority plan without adapters must surface an error")
	}
	if _, _, err := svc.ApplyPriority(); err == nil {
		t.Fatalf("ApplyPriority must fail without configured adapters")
	}
	if err := svc.RestorePriority(); err == nil {
		t.Fatalf("RestorePriority without a backup must fail")
	}
	if _, err := svc.LaunchApp("chrome"); err == nil {
		t.Fatalf("LaunchApp must require a running proxy")
	}
	if status.Logs == nil || status.NICStats == nil {
		t.Fatalf("status slices must be non-nil for JSON: %+v", status)
	}
}

func TestMergeEnvOverridesCaseInsensitively(t *testing.T) {
	base := []string{"PATH=C:\\Windows", "https_proxy=http://old:1", "KEEP=1"}
	merged := mergeEnv(base, map[string]string{"HTTPS_PROXY": "http://new:2", "KEEP": "2"})
	joined := strings.Join(merged, "\n")
	if strings.Contains(joined, "http://old:1") {
		t.Fatalf("lower-case inherited proxy was not replaced: %v", merged)
	}
	if !strings.Contains(joined, "HTTPS_PROXY=http://new:2") || !strings.Contains(joined, "PATH=C:\\Windows") {
		t.Fatalf("env overlay broken: %v", merged)
	}
}

func TestStatusNeverEmitsNullSlices(t *testing.T) {
	svc, err := NewService(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { svc.Stop() })
	encoded, err := json.Marshal(svc.Status())
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	raw := string(encoded)
	for _, nullField := range []string{`"changes":null`, `"adapters":null`, `"apps":null`, `"nic_stats":null`, `"logs":null`} {
		if strings.Contains(raw, nullField) {
			t.Fatalf("status contains %s: %s", nullField, raw)
		}
	}
	plan, err := BuildPriorityPlan(PrioritySettings{Enabled: true, CampusMetric: 10, HotspotMetric: 60}, nil, "a", "b")
	if err == nil {
		t.Fatal("expected plan error when adapters are missing")
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	if strings.Contains(string(b), `"changes":null`) {
		t.Fatalf("plan contains null changes: %s", b)
	}
}
