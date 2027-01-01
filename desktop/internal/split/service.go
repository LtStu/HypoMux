package split

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Version is the derived tool version reported in status snapshots.
const Version = "1.0.0"

// Service is the single owner of the split configuration, the priority
// backup and the running local proxy. The desktop workspace drives it through
// the Agent control methods.
type Service struct {
	mu         sync.Mutex
	configPath string
	backupPath string
	profileDir string
	cfg        Config
	adapters   []Adapter
	backup     *PriorityBackup

	proxy *Proxy
	srv   *Server

	samples map[int]counterSample
	now     func() time.Time
}

type counterSample struct {
	at time.Time
	rx uint64
	tx uint64
}

// NewService loads the configuration and priority backup from disk.
func NewService(configPath string) (*Service, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	cfg, err := LoadConfig(abs)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(abs)
	svc := &Service{
		configPath: abs,
		backupPath: filepath.Join(dir, "priority-backup.json"),
		profileDir: filepath.Join(dir, "profiles"),
		cfg:        cfg,
		samples:    map[int]counterSample{},
		now:        time.Now,
	}
	if backup, err := readBackup(svc.backupPath); err == nil {
		svc.backup = backup
	}
	return svc, nil
}

func readBackup(path string) (*PriorityBackup, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var backup PriorityBackup
	if err := json.Unmarshal(data, &backup); err != nil {
		return nil, err
	}
	return &backup, nil
}

func writeBackup(path string, backup *PriorityBackup) error {
	data, err := json.MarshalIndent(backup, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

// ConfigPath returns the absolute configuration file path.
func (s *Service) ConfigPath() string { return s.configPath }

// Config returns a copy of the current configuration.
func (s *Service) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Adapters returns the most recent adapter enumeration.
func (s *Service) Adapters() []Adapter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Adapter(nil), s.adapters...)
}

// RefreshAdapters re-enumerates the adapters and updates the live pinner.
func (s *Service) RefreshAdapters() ([]Adapter, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshLocked()
}

func (s *Service) refreshLocked() ([]Adapter, error) {
	adapters, err := ListAdapters()
	if err != nil {
		return nil, err
	}
	s.adapters = adapters
	s.applyRuntimeLocked()
	return adapters, nil
}

// applyRuntimeLocked pushes adapter/DNS/upstream/pause changes into the
// running proxy without restarting its listeners.
func (s *Service) applyRuntimeLocked() {
	if s.proxy == nil {
		return
	}
	pinner := s.pinnerLocked()
	s.proxy.SetPinner(pinner)
	s.proxy.SetResolver(s.resolverLocked(pinner))
	s.proxy.SetUpstream(s.cfg.Upstream)
	s.proxy.SetPaused(s.cfg.Paused)
}

func (s *Service) hotspotAdapterLocked() (Adapter, bool) {
	return FindAdapter(s.adapters, s.cfg.HotspotAdapter)
}

// pinnerLocked returns the pinner for the configured hotspot adapter. A
// disconnected adapter yields a pinner that is not Ready, so dial attempts
// fail with ErrHotspotUnavailable instead of using the wired default route.
func (s *Service) pinnerLocked() Pinner {
	adapter, ok := s.hotspotAdapterLocked()
	if !ok || !adapter.Up || adapter.IPv4 == "" {
		return Pinner{}
	}
	return NewPinner(adapter)
}

func (s *Service) resolverLocked(pinner Pinner) *Resolver {
	var servers []string
	if s.cfg.DNS.Mode == DNSModeStatic {
		servers = s.cfg.DNS.Servers
	} else if adapter, ok := s.hotspotAdapterLocked(); ok {
		servers = adapter.DNS
	}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return pinner.DialPinned(ctx, network, address)
	}
	return NewResolver(servers, dial)
}

// BuildProxy constructs a proxy core from the current configuration.
func (s *Service) buildProxyLocked() *Proxy {
	pinner := s.pinnerLocked()
	return NewProxy(ProxyOptions{
		Pinner:   &pinner,
		Resolver: s.resolverLocked(pinner),
		Upstream: s.cfg.Upstream,
		Paused:   s.cfg.Paused,
	})
}

// Start begins listening on the loopback SOCKS5 and HTTP ports.
func (s *Service) Start() (Endpoints, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil && s.srv.Running() {
		return s.srv.Endpoints(), nil
	}
	if _, err := s.refreshLocked(); err != nil {
		return Endpoints{}, err
	}
	proxy := s.buildProxyLocked()
	server := NewServer(proxy)
	endpoints, err := server.Start(s.cfg.ListenHost, s.cfg.SOCKSPort, s.cfg.HTTPPort)
	if err != nil {
		return Endpoints{}, fmt.Errorf("启动本地代理端口失败：%w", err)
	}
	s.proxy, s.srv = proxy, server
	return endpoints, nil
}

// Stop closes the listeners.
func (s *Service) Stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv, s.proxy = nil, nil
	s.mu.Unlock()
	if srv != nil {
		srv.Stop()
	}
}

// Running reports whether the proxy listeners are active.
func (s *Service) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.srv != nil && s.srv.Running()
}

// Endpoints returns the bound loopback addresses.
func (s *Service) Endpoints() Endpoints {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv == nil {
		return Endpoints{}
	}
	return s.srv.Endpoints()
}

// ApplyConfig validates, persists and applies a new configuration. Listeners
// are restarted when they were running and the ports changed.
func (s *Service) ApplyConfig(cfg Config) (Config, error) {
	normalized, err := cfg.Normalize()
	if err != nil {
		return Config{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := SaveConfig(s.configPath, normalized); err != nil {
		return Config{}, fmt.Errorf("保存配置失败：%w", err)
	}
	s.cfg = normalized
	if s.srv != nil && s.srv.Running() {
		old := s.srv.Endpoints()
		wantSOCKS := net.JoinHostPort(normalized.ListenHost, fmt.Sprintf("%d", normalized.SOCKSPort))
		wantHTTP := net.JoinHostPort(normalized.ListenHost, fmt.Sprintf("%d", normalized.HTTPPort))
		if old.SOCKS != wantSOCKS || old.HTTP != wantHTTP {
			s.stopLocked()
			if _, err := s.refreshLocked(); err != nil {
				return normalized, err
			}
			proxy := s.buildProxyLocked()
			server := NewServer(proxy)
			endpoints, startErr := server.Start(normalized.ListenHost, normalized.SOCKSPort, normalized.HTTPPort)
			if startErr != nil {
				return normalized, fmt.Errorf("配置已保存，但新端口启动失败：%w", startErr)
			}
			s.proxy, s.srv = proxy, server
			_ = endpoints
			return normalized, nil
		}
	}
	if _, err := s.refreshLocked(); err != nil {
		// The configuration is saved; adapters may be temporarily unavailable.
		return normalized, nil
	}
	_ = os.MkdirAll(s.profileDir, 0o755)
	return normalized, nil
}

func (s *Service) stopLocked() {
	if s.srv != nil {
		s.srv.Stop()
	}
	s.srv, s.proxy = nil, nil
}

// SetPaused flips the pause switch and persists it.
func (s *Service) SetPaused(paused bool) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg
	next.Paused = paused
	normalized, err := next.Normalize()
	if err != nil {
		return Config{}, err
	}
	if _, err := SaveConfig(s.configPath, normalized); err != nil {
		return Config{}, err
	}
	s.cfg = normalized
	if s.proxy != nil {
		s.proxy.SetPaused(paused)
	}
	return normalized, nil
}

// BuildLaunch compiles the launch spec for a configured application.
func (s *Service) BuildLaunch(appID string) (LaunchSpec, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, app := range s.cfg.Apps {
		if app.ID == appID {
			endpoint := ProxyEndpoint{
				HTTPAddress:  net.JoinHostPort(s.cfg.ListenHost, fmt.Sprintf("%d", s.cfg.HTTPPort)),
				SOCKSAddress: net.JoinHostPort(s.cfg.ListenHost, fmt.Sprintf("%d", s.cfg.SOCKSPort)),
			}
			return BuildLaunch(app, endpoint, s.profileDir)
		}
	}
	return LaunchSpec{}, fmt.Errorf("未找到应用 %s", appID)
}

// PriorityPlan computes the pending adapter metric changes.
func (s *Service) PriorityPlan() (PriorityPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return PriorityPlan{}, err
	}
	return BuildPriorityPlan(s.cfg.Priority, s.adapters, s.cfg.CampusAdapter, s.cfg.HotspotAdapter)
}

// ApplyPriority writes the planned metric and policy changes and records a
// backup for RestorePriority.
func (s *Service) ApplyPriority() (PriorityPlan, PriorityBackup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.refreshLocked(); err != nil {
		return PriorityPlan{}, PriorityBackup{}, err
	}
	plan, err := BuildPriorityPlan(s.cfg.Priority, s.adapters, s.cfg.CampusAdapter, s.cfg.HotspotAdapter)
	if err != nil {
		return PriorityPlan{}, PriorityBackup{}, err
	}
	if !s.cfg.Priority.Enabled {
		return plan, PriorityBackup{}, errors.New("未启用“网卡优先级自动调整”，请先在配置中开启")
	}
	backup, err := ApplyPriority(plan, DefaultPriorityOps())
	if err != nil {
		return plan, PriorityBackup{}, err
	}
	s.backup = &backup
	if err := writeBackup(s.backupPath, &backup); err != nil {
		return plan, backup, fmt.Errorf("网卡优先级已调整，但保存恢复记录失败：%w", err)
	}
	if _, err := s.refreshLocked(); err != nil {
		// keep going: adapters refresh is best effort here
		_ = err
	}
	return plan, backup, nil
}

// RestorePriority undoes the last ApplyPriority.
func (s *Service) RestorePriority() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backup == nil {
		return errors.New("没有可恢复的网卡优先级记录")
	}
	backup := s.backup.Clone()
	if err := RestorePriority(backup, DefaultPriorityOps()); err != nil {
		return err
	}
	s.backup = nil
	if err := os.Remove(s.backupPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, _ = s.refreshLocked()
	return nil
}

// Backup returns the saved priority backup, if any.
func (s *Service) Backup() *PriorityBackup {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backup == nil {
		return nil
	}
	clone := s.backup.Clone()
	return &clone
}

// RoleAdapter describes the adapter bound to one role of the chain.
type RoleAdapter struct {
	Role      string   `json:"role"`
	AdapterID string   `json:"adapter_id"`
	Found     bool     `json:"found"`
	Adapter   *Adapter `json:"adapter,omitempty"`
	Problem   string   `json:"problem,omitempty"`
}

// NICStat is a live per-adapter throughput sample.
type NICStat struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Role      string  `json:"role"`
	Online    bool    `json:"online"`
	RxBytes   uint64  `json:"rx_bytes"`
	TxBytes   uint64  `json:"tx_bytes"`
	RxRate    float64 `json:"rx_rate"`
	TxRate    float64 `json:"tx_rate"`
	Available bool    `json:"available"`
}

// Status is the aggregate snapshot served to the desktop workspace.
type Status struct {
	Version         string          `json:"version"`
	GeneratedAt     time.Time       `json:"generated_at"`
	Config          Config          `json:"config"`
	ConfigPath      string          `json:"config_path"`
	Running         bool            `json:"running"`
	Endpoints       Endpoints       `json:"endpoints"`
	Stats           ProxyStats      `json:"stats"`
	Adapters        []Adapter       `json:"adapters"`
	Hotspot         RoleAdapter     `json:"hotspot"`
	Campus          RoleAdapter     `json:"campus"`
	HotspotReady    bool            `json:"hotspot_ready"`
	Paused          bool            `json:"paused"`
	UpstreamSummary string          `json:"upstream_summary"`
	Elevated        bool            `json:"elevated"`
	PriorityPlan    PriorityPlan    `json:"priority_plan"`
	PriorityPlanErr string          `json:"priority_plan_error,omitempty"`
	Backup          *PriorityBackup `json:"backup,omitempty"`
	NICStats        []NICStat       `json:"nic_stats"`
	Logs            []LogEntry      `json:"logs"`
	Warnings        []string        `json:"warnings,omitempty"`
}

func (s *Service) roleLocked(role, id string) RoleAdapter {
	result := RoleAdapter{Role: role, AdapterID: id}
	if strings.TrimSpace(id) == "" {
		result.Problem = "尚未选择网卡"
		return result
	}
	adapter, ok := FindAdapter(s.adapters, id)
	if !ok {
		result.Problem = "找不到该网卡（可能已拔出或已被移除）"
		return result
	}
	result.Found = true
	result.Adapter = &adapter
	if !adapter.Up {
		result.Problem = "网卡未连接"
		return result
	}
	if adapter.IPv4 == "" {
		result.Problem = "网卡尚未获取 IPv4 地址"
	}
	return result
}

// Status snapshots everything the UI needs. It refreshes adapters and reads
// interface counters so rates can be compared between wired and hotspot NICs.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.refreshLocked()

	now := s.now()
	status := Status{
		Version:     Version,
		GeneratedAt: now,
		Config:      s.cfg,
		ConfigPath:  s.configPath,
		Running:     s.srv != nil && s.srv.Running(),
		Elevated:    IsElevated(),
		Paused:      s.cfg.Paused,
		Adapters:    append([]Adapter(nil), s.adapters...),
		Hotspot:     s.roleLocked("hotspot", s.cfg.HotspotAdapter),
		Campus:      s.roleLocked("campus", s.cfg.CampusAdapter),
	}
	if s.srv != nil {
		status.Endpoints = s.srv.Endpoints()
	}
	if s.proxy != nil {
		status.Stats = s.proxy.Stats()
		status.Logs = s.proxy.Logs()
	}
	if status.Logs == nil {
		status.Logs = []LogEntry{}
	}
	status.HotspotReady = status.Hotspot.Found && status.Hotspot.Problem == ""
	if status.Config.Upstream.Mode == "" || status.Config.Upstream.Mode == UpstreamNone {
		status.UpstreamSummary = "直连：由 HypoMux 直接把流量绑定到热点网卡发出"
	} else {
		status.UpstreamSummary = fmt.Sprintf("%s → %s", status.Config.Upstream.Mode, status.Config.Upstream.Address)
	}
	if s.backup != nil {
		clone := s.backup.Clone()
		status.Backup = &clone
	}
	if plan, err := BuildPriorityPlan(s.cfg.Priority, s.adapters, s.cfg.CampusAdapter, s.cfg.HotspotAdapter); err == nil {
		status.PriorityPlan = plan
	} else {
		status.PriorityPlanErr = err.Error()
	}
	// Keep slice fields non-nil so the JSON contract never emits null arrays
	// to the desktop UI.
	if status.PriorityPlan.Changes == nil {
		status.PriorityPlan.Changes = []MetricChange{}
	}
	if status.Adapters == nil {
		status.Adapters = []Adapter{}
	}
	if status.Config.Apps == nil {
		status.Config.Apps = []AppRule{}
	}
	status.Warnings = s.warningsLocked(&status)
	status.NICStats = s.nicStatsLocked(&status, now)
	if status.NICStats == nil {
		status.NICStats = []NICStat{}
	}
	return status
}

func (s *Service) warningsLocked(status *Status) []string {
	var warnings []string
	if status.Hotspot.Found && status.Hotspot.Adapter != nil {
		adapter := status.Hotspot.Adapter
		if strings.HasPrefix(adapter.IPv4, "169.254.") {
			warnings = append(warnings, "热点网卡只有自动私有地址(169.254.x.x)，手机热点可能尚未完成拨号")
		}
		if adapter.Type != AdapterWiFi && adapter.Type != AdapterEthernet {
			warnings = append(warnings, "热点网卡类型不是常见的 Wi-Fi/以太网，请确认选择正确")
		}
	}
	for _, warning := range status.PriorityPlan.Warnings {
		if !containsString(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	if status.Running && !status.Paused && !status.HotspotReady {
		warnings = append(warnings, "分流已开启但热点网卡不可用：名单内的应用将无法联网，这是预期的断网保护")
	}
	if status.Config.DNS.Mode == DNSModeAdapter && status.Hotspot.Found && status.Hotspot.Adapter != nil && len(status.Hotspot.Adapter.DNS) == 0 {
		warnings = append(warnings, "热点网卡没有下发 DNS 服务器；直连模式下请在配置中改用静态 DNS，否则域名无法解析")
	}
	if !status.Elevated {
		warnings = append(warnings, "当前不是管理员权限：网卡跃点数与连接策略的写入会失败，本地代理解析与分流不受影响")
	}
	return warnings
}

func (s *Service) nicStatsLocked(status *Status, now time.Time) []NICStat {
	stats := make([]NICStat, 0, len(s.adapters))
	for _, adapter := range s.adapters {
		stat := NICStat{ID: adapter.ID, Name: adapter.Name, Online: adapter.Up}
		switch {
		case adapter.ID == s.cfg.HotspotAdapter:
			stat.Role = "hotspot"
		case adapter.ID == s.cfg.CampusAdapter:
			stat.Role = "campus"
		}
		rx, tx, err := InterfaceCounters(adapter.IfIndex)
		if err == nil {
			stat.Available = true
			stat.RxBytes, stat.TxBytes = rx, tx
			if previous, ok := s.samples[adapter.IfIndex]; ok {
				elapsed := now.Sub(previous.at).Seconds()
				if elapsed > 0.05 {
					stat.RxRate = rateDelta(previous.rx, rx) / elapsed
					stat.TxRate = rateDelta(previous.tx, tx) / elapsed
				}
			}
			s.samples[adapter.IfIndex] = counterSample{at: now, rx: rx, tx: tx}
		}
		stats = append(stats, stat)
	}
	sort.SliceStable(stats, func(i, j int) bool {
		return roleRank(stats[i].Role) < roleRank(stats[j].Role)
	})
	return stats
}

func roleRank(role string) int {
	switch role {
	case "hotspot":
		return 0
	case "campus":
		return 1
	default:
		return 2
	}
}

// rateDelta handles 64-bit counter wrap defensively.
func rateDelta(previous, current uint64) float64 {
	if current >= previous {
		return float64(current - previous)
	}
	return 0
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
