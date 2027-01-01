// Package split implements the dual-NIC physical split (双网卡物理分流) data
// path used by the HypoMux physical split workspace: a loopback-only SOCKS5/HTTP proxy whose outbound
// sockets are pinned to one egress adapter (usually the phone hotspot), while
// unlisted applications keep using the default route (usually the campus
// Ethernet). It deliberately does not create a TUN device or touch the system
// proxy, so nothing outside the list is ever steered away from the wired NIC.
package split

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	ConfigVersion = 1

	DefaultSOCKSPort = 10800
	DefaultHTTPPort  = 10801

	DefaultCampusMetric  = 10
	DefaultHotspotMetric = 60
)

// UpstreamMode selects how the local proxy reaches destinations. "none" dials
// the destination directly from the pinned hotspot adapter (the hotspot is the
// internet path itself). The other modes chain to a proxy application such as
// Clash/mihomo, Xray or v2rayN that listens on this machine.
type UpstreamMode string

const (
	UpstreamNone   UpstreamMode = "none"
	UpstreamSOCKS5 UpstreamMode = "socks5"
	UpstreamHTTP   UpstreamMode = "http"
)

type Upstream struct {
	Mode     UpstreamMode `json:"mode"`
	Address  string       `json:"address,omitempty"`
	Username string       `json:"username,omitempty"`
	Password string       `json:"password,omitempty"`
}

// DNSSettings controls how host names are resolved when Upstream.Mode is
// "none". "adapter" sends the queries to the DNS servers of the hotspot
// adapter through sockets pinned to that same adapter, which keeps lookups
// off the campus DNS. "static" uses the explicitly listed servers with the
// same pinning.
type DNSSettings struct {
	Mode    string   `json:"mode"`
	Servers []string `json:"servers,omitempty"`
}

const (
	DNSModeAdapter = "adapter"
	DNSModeStatic  = "static"
)

// PrioritySettings drives step 1 of the chain: the wired NIC keeps a lower
// interface metric (higher priority) than the hotspot NIC, and the Windows
// "minimize the number of simultaneous connections" policy is turned off so
// both adapters stay connected at once.
type PrioritySettings struct {
	Enabled                    bool `json:"enabled"`
	CampusMetric               int  `json:"campus_metric"`
	HotspotMetric              int  `json:"hotspot_metric"`
	DisableMinimizeConnections bool `json:"disable_minimize_connections"`
}

type AppKind string

const (
	AppChromium AppKind = "chromium"
	AppElectron AppKind = "electron"
	AppEnv      AppKind = "env"
	AppCustom   AppKind = "custom"
)

// AppRule describes one application that should be launched through the split
// proxy. Chromium-family browsers receive proxy command-line switches and a
// host-resolver rule that removes local DNS; environment-driven tools receive
// HTTP(S)_PROXY/ALL_PROXY variables.
type AppRule struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Path           string            `json:"path"`
	Kind           AppKind           `json:"kind"`
	Args           []string          `json:"args,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	IsolateProfile bool              `json:"isolate_profile,omitempty"`
	Bypass         []string          `json:"bypass,omitempty"`
	WorkingDir     string            `json:"working_dir,omitempty"`
}

type Config struct {
	Version        int              `json:"version"`
	HotspotAdapter string           `json:"hotspot_adapter"`
	CampusAdapter  string           `json:"campus_adapter"`
	ListenHost     string           `json:"listen_host"`
	SOCKSPort      int              `json:"socks_port"`
	HTTPPort       int              `json:"http_port"`
	Upstream       Upstream         `json:"upstream"`
	DNS            DNSSettings      `json:"dns"`
	Priority       PrioritySettings `json:"priority"`
	Apps           []AppRule        `json:"apps"`
	Paused         bool             `json:"paused"`
}

func Defaults() Config {
	return Config{
		Version:    ConfigVersion,
		ListenHost: "127.0.0.1",
		SOCKSPort:  DefaultSOCKSPort,
		HTTPPort:   DefaultHTTPPort,
		Upstream:   Upstream{Mode: UpstreamNone},
		DNS:        DNSSettings{Mode: DNSModeAdapter},
		Priority: PrioritySettings{
			Enabled:                    true,
			CampusMetric:               DefaultCampusMetric,
			HotspotMetric:              DefaultHotspotMetric,
			DisableMinimizeConnections: true,
		},
		Apps: []AppRule{},
	}
}

// Normalize trims and validates the configuration, filling defaults for empty
// optional fields. It never rewrites the adapter IDs: an unknown ID is
// reported by the service layer once adapters have been enumerated.
func (c Config) Normalize() (Config, error) {
	if c.Version == 0 {
		c.Version = ConfigVersion
	}
	if c.Version != ConfigVersion {
		return Config{}, fmt.Errorf("不支持的配置版本 %d", c.Version)
	}
	c.HotspotAdapter = strings.TrimSpace(c.HotspotAdapter)
	c.CampusAdapter = strings.TrimSpace(c.CampusAdapter)
	c.ListenHost = strings.TrimSpace(c.ListenHost)
	if c.ListenHost == "" {
		c.ListenHost = "127.0.0.1"
	}
	if ip := net.ParseIP(c.ListenHost); ip == nil || !ip.IsLoopback() {
		return Config{}, errors.New("本地代理只能监听回环地址(127.0.0.1 或 ::1)，避免被局域网其他设备使用")
	}
	if c.SOCKSPort == 0 {
		c.SOCKSPort = DefaultSOCKSPort
	}
	if c.HTTPPort == 0 {
		c.HTTPPort = DefaultHTTPPort
	}
	if c.SOCKSPort < 1 || c.SOCKSPort > 65535 || c.HTTPPort < 1 || c.HTTPPort > 65535 {
		return Config{}, errors.New("本地代理端口必须在 1-65535 之间")
	}
	if c.SOCKSPort == c.HTTPPort {
		return Config{}, errors.New("SOCKS5 与 HTTP 端口不能相同")
	}
	if c.HotspotAdapter != "" && c.HotspotAdapter == c.CampusAdapter {
		return Config{}, errors.New("热点网卡与有线网卡不能是同一张网卡")
	}

	c.Upstream.Mode = UpstreamMode(strings.ToLower(strings.TrimSpace(string(c.Upstream.Mode))))
	if c.Upstream.Mode == "" {
		c.Upstream.Mode = UpstreamNone
	}
	c.Upstream.Address = strings.TrimSpace(c.Upstream.Address)
	switch c.Upstream.Mode {
	case UpstreamNone, UpstreamSOCKS5, UpstreamHTTP:
	default:
		return Config{}, fmt.Errorf("不支持的上游代理模式 %q", c.Upstream.Mode)
	}
	if c.Upstream.Mode != UpstreamNone {
		host, port, err := splitHostPort(c.Upstream.Address)
		if err != nil || host == "" || port == 0 {
			return Config{}, errors.New("上游代理地址必须是 主机:端口 格式")
		}
	}

	if c.DNS.Mode == "" {
		c.DNS.Mode = DNSModeAdapter
	}
	c.DNS.Mode = strings.ToLower(strings.TrimSpace(c.DNS.Mode))
	switch c.DNS.Mode {
	case DNSModeAdapter, DNSModeStatic:
	default:
		return Config{}, fmt.Errorf("不支持的 DNS 模式 %q", c.DNS.Mode)
	}
	servers := make([]string, 0, len(c.DNS.Servers))
	for _, s := range c.DNS.Servers {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if net.ParseIP(s) == nil {
			return Config{}, fmt.Errorf("DNS 服务器 %q 不是合法的 IP 地址", s)
		}
		if !slices.Contains(servers, s) {
			servers = append(servers, s)
		}
	}
	c.DNS.Servers = servers
	if c.DNS.Mode == DNSModeStatic && len(servers) == 0 {
		return Config{}, errors.New("静态 DNS 模式至少需要一个 DNS 服务器地址")
	}

	if c.Priority.CampusMetric == 0 {
		c.Priority.CampusMetric = DefaultCampusMetric
	}
	if c.Priority.HotspotMetric == 0 {
		c.Priority.HotspotMetric = DefaultHotspotMetric
	}
	if c.Priority.CampusMetric < 1 || c.Priority.CampusMetric > 9999 || c.Priority.HotspotMetric < 1 || c.Priority.HotspotMetric > 9999 {
		return Config{}, errors.New("网卡跃点数必须在 1-9999 之间")
	}
	if c.Priority.HotspotMetric <= c.Priority.CampusMetric {
		return Config{}, errors.New("热点网卡的跃点数必须大于有线网卡，默认流量才会优先走有线")
	}

	if c.Apps == nil {
		c.Apps = []AppRule{}
	}
	seen := make(map[string]struct{}, len(c.Apps))
	apps := make([]AppRule, 0, len(c.Apps))
	for i, app := range c.Apps {
		normalized, err := app.normalize(i)
		if err != nil {
			return Config{}, err
		}
		key := strings.ToLower(normalized.ID)
		if _, dup := seen[key]; dup {
			return Config{}, fmt.Errorf("应用规则 ID 重复：%s", normalized.ID)
		}
		seen[key] = struct{}{}
		apps = append(apps, normalized)
	}
	c.Apps = apps
	return c, nil
}

func (a AppRule) normalize(index int) (AppRule, error) {
	a.ID = strings.TrimSpace(a.ID)
	a.Name = strings.TrimSpace(a.Name)
	a.Path = strings.TrimSpace(a.Path)
	a.Kind = AppKind(strings.ToLower(strings.TrimSpace(string(a.Kind))))
	if a.Path == "" {
		return AppRule{}, fmt.Errorf("第 %d 条应用规则缺少程序路径", index+1)
	}
	if a.Name == "" {
		a.Name = filepath.Base(a.Path)
	}
	if a.ID == "" {
		a.ID = fmt.Sprintf("app-%d", index+1)
	}
	if a.Kind == "" {
		a.Kind = DetectKind(a.Path)
	}
	switch a.Kind {
	case AppChromium, AppElectron, AppEnv, AppCustom:
	default:
		return AppRule{}, fmt.Errorf("应用 %s 的类型 %q 无效", a.Name, a.Kind)
	}
	if a.Args == nil {
		a.Args = []string{}
	}
	bypass := make([]string, 0, len(a.Bypass))
	for _, entry := range a.Bypass {
		entry = strings.TrimSpace(entry)
		if entry != "" && !slices.Contains(bypass, entry) {
			bypass = append(bypass, entry)
		}
	}
	a.Bypass = bypass
	return a, nil
}

// DetectKind guesses how an executable accepts proxy configuration.
func DetectKind(path string) AppKind {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "chrome", "msedge", "brave", "chromium", "vivaldi", "opera", "thorium", "librewolf", "waterfox":
		return AppChromium
	case "code", "cursor", "windsurf", "trae", "claude", "discord", "slack", "obsidian", "postman", "figma", "notion", "cherry-studio", "cherrystudio", "lm-studio", "lmstudio":
		return AppElectron
	case "git", "node", "npm", "pnpm", "yarn", "python", "python3", "pip", "uv", "cargo", "go", "curl", "wget", "ssh", "gh", "docker":
		return AppEnv
	default:
		return AppCustom
	}
}

// LoadConfig reads a configuration file. A missing file yields Defaults.
func LoadConfig(path string) (Config, error) {
	defaults := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		return Config{}, err
	}
	cfg := defaults
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("配置文件格式错误：%w", err)
	}
	return cfg.Normalize()
}

// SaveConfig writes the normalized configuration atomically.
func SaveConfig(path string, cfg Config) (Config, error) {
	normalized, err := cfg.Normalize()
	if err != nil {
		return Config{}, err
	}
	data, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return Config{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return Config{}, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return Config{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return Config{}, err
	}
	return normalized, nil
}

// splitHostPort parses "host:port" and validates the port range.
func splitHostPort(address string) (string, int, error) {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, errors.New("端口无效")
	}
	return host, port, nil
}

func (c Config) DialsUpstream() bool { return c.Upstream.Mode != UpstreamNone }
