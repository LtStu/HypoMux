package split

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsNormalize(t *testing.T) {
	cfg, err := Defaults().Normalize()
	if err != nil {
		t.Fatalf("defaults must be valid: %v", err)
	}
	if cfg.ListenHost != "127.0.0.1" || cfg.SOCKSPort != DefaultSOCKSPort || cfg.HTTPPort != DefaultHTTPPort {
		t.Fatalf("unexpected listener defaults: %+v", cfg)
	}
	if cfg.Priority.CampusMetric >= cfg.Priority.HotspotMetric {
		t.Fatalf("wired metric must be lower than hotspot metric: %+v", cfg.Priority)
	}
	if cfg.Upstream.Mode != UpstreamNone || cfg.DNS.Mode != DNSModeAdapter {
		t.Fatalf("unexpected egress defaults: %+v %+v", cfg.Upstream, cfg.DNS)
	}
}

func TestNormalizeRejectsInvalidValues(t *testing.T) {
	cases := map[string]func(*Config){
		"non-loopback listener": func(c *Config) { c.ListenHost = "0.0.0.0" },
		"same ports":            func(c *Config) { c.SOCKSPort, c.HTTPPort = 1080, 1080 },
		"port out of range":     func(c *Config) { c.HTTPPort = 70000 },
		"same adapters":         func(c *Config) { c.HotspotAdapter, c.CampusAdapter = `\\GUID-A`, `\\GUID-A` },
		"unknown upstream":      func(c *Config) { c.Upstream.Mode = "wireguard" },
		"upstream without port": func(c *Config) { c.Upstream = Upstream{Mode: UpstreamSOCKS5, Address: "127.0.0.1"} },
		"static dns without server": func(c *Config) {
			c.DNS = DNSSettings{Mode: DNSModeStatic}
		},
		"invalid dns server": func(c *Config) {
			c.DNS = DNSSettings{Mode: DNSModeStatic, Servers: []string{"dns.example.com"}}
		},
		"hotspot not slower": func(c *Config) {
			c.Priority.CampusMetric, c.Priority.HotspotMetric = 60, 10
		},
		"app without path": func(c *Config) {
			c.Apps = []AppRule{{Name: "Chrome", Kind: AppChromium}}
		},
		"app invalid kind": func(c *Config) {
			c.Apps = []AppRule{{ID: "x", Path: "C:/x.exe", Kind: "magic"}}
		},
		"duplicate app ids": func(c *Config) {
			c.Apps = []AppRule{{ID: "dup", Path: "C:/a.exe", Kind: AppEnv}, {ID: "DUP", Path: "C:/b.exe", Kind: AppEnv}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := Defaults()
			mutate(&cfg)
			if _, err := cfg.Normalize(); err == nil {
				t.Fatalf("expected validation error for %s", name)
			}
		})
	}
}

func TestNormalizeFillsAppDefaults(t *testing.T) {
	cfg := Defaults()
	cfg.HotspotAdapter = `\\HOTSPOT`
	cfg.CampusAdapter = `\\CAMPUS`
	cfg.Apps = []AppRule{{Path: `C:\Program Files\Google\Chrome\Application\chrome.exe`}}
	cfg.DNS = DNSSettings{Mode: " Adapter ", Servers: []string{" 1.1.1.1 ", "1.1.1.1", ""}}
	normalized, err := cfg.Normalize()
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	app := normalized.Apps[0]
	if app.ID != "app-1" || app.Name != "chrome.exe" || app.Kind != AppChromium {
		t.Fatalf("app defaults not filled: %+v", app)
	}
	if len(normalized.DNS.Servers) != 1 || normalized.DNS.Servers[0] != "1.1.1.1" {
		t.Fatalf("dns servers not cleaned: %+v", normalized.DNS.Servers)
	}
}

func TestDetectKind(t *testing.T) {
	cases := map[string]AppKind{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`: AppChromium,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`:         AppChromium,
		`C:\Users\me\AppData\Local\Programs\Cursor\Cursor.exe`:          AppElectron,
		`C:\Program Files\Git\cmd\git.exe`:                              AppEnv,
		`C:\Windows\System32\notepad.exe`:                               AppCustom,
		`C:\Tools\my-tool.exe`:                                          AppCustom,
	}
	for path, want := range cases {
		if got := DetectKind(path); got != want {
			t.Errorf("DetectKind(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unexpected file state: %v", err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("missing config should return defaults: %v", err)
	}
	if loaded.SOCKSPort != DefaultSOCKSPort {
		t.Fatalf("unexpected defaults: %+v", loaded)
	}
	loaded.HotspotAdapter = `\\HOTSPOT`
	loaded.Apps = []AppRule{{ID: "chrome", Path: `C:\chrome.exe`, Kind: AppChromium, IsolateProfile: true}}
	if _, err := SaveConfig(path, loaded); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded.HotspotAdapter = `\\HOTSPOT`
	again, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if again.HotspotAdapter != `\\HOTSPOT` || len(again.Apps) != 1 || !again.Apps[0].IsolateProfile {
		t.Fatalf("round trip mismatch: %+v", again)
	}
}

func TestNormalizeBypassTrimmed(t *testing.T) {
	rule := AppRule{Path: `C:\x\chrome.exe`, Bypass: []string{" *.corp.example ", "", "*.corp.example", "10.0.0.0/8"}}
	normalized, err := rule.normalize(0)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if strings.Join(normalized.Bypass, "|") != "*.corp.example|10.0.0.0/8" {
		t.Fatalf("bypass not normalized: %v", normalized.Bypass)
	}
}
