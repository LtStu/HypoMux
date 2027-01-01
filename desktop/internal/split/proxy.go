package split

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Egress modes recorded in traces and logs.
const (
	ModeHotspot  = "hotspot"  // direct dial pinned to the hotspot adapter
	ModeUpstream = "upstream" // chained to a local/remote proxy application
	ModePaused   = "paused"   // pause switch: default route (wired)
	ModeLoopback = "loopback" // loopback destination, never leaves the host
)

// Trace describes how one proxied connection left (or would leave) the host.
type Trace struct {
	Mode       string `json:"mode"`
	Adapter    string `json:"adapter,omitempty"`
	ResolvedIP string `json:"resolved_ip,omitempty"`
	Upstream   string `json:"upstream,omitempty"`
}

// LogEntry is one completed proxied connection.
type LogEntry struct {
	Time       time.Time `json:"time"`
	Proto      string    `json:"proto"`
	Target     string    `json:"target"`
	Trace
	DurationMs int64  `json:"duration_ms"`
	BytesUp    int64  `json:"bytes_up"`
	BytesDown  int64  `json:"bytes_down"`
	Error      string `json:"error,omitempty"`
}

// ProxyStats is a snapshot of proxy activity.
type ProxyStats struct {
	Active   int64 `json:"active"`
	Total    int64 `json:"total"`
	Failed   int64 `json:"failed"`
	BytesUp  int64 `json:"bytes_up"`
	BytesDown int64 `json:"bytes_down"`
}

// ProxyOptions configures a Proxy.
type ProxyOptions struct {
	Pinner      *Pinner
	Resolver    *Resolver
	Upstream    Upstream
	Paused      bool
	Timeout     time.Duration
	LogCapacity int
}

// Proxy is the protocol-independent core: it decides the egress path for each
// target and records what happened.
type Proxy struct {
	mu       sync.RWMutex
	pinner   Pinner
	hasPin   bool
	resolver *Resolver
	upstream Upstream
	paused   bool
	timeout  time.Duration
	plain    *net.Dialer

	logMu     sync.Mutex
	logs      []LogEntry
	logStart  int
	logCount  int
	active    atomic.Int64
	total     atomic.Int64
	failed    atomic.Int64
	bytesUp   atomic.Int64
	bytesDown atomic.Int64
}

// NewProxy builds a proxy core. A nil Pinner is allowed: only the paused mode
// and loopback destinations work, which is useful for tests.
func NewProxy(options ProxyOptions) *Proxy {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	capacity := options.LogCapacity
	if capacity <= 0 {
		capacity = 200
	}
	p := &Proxy{
		resolver: options.Resolver,
		upstream: options.Upstream,
		paused:   options.Paused,
		timeout:  timeout,
		plain:    &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second},
		logs:     make([]LogEntry, capacity),
	}
	if options.Pinner != nil {
		p.pinner = *options.Pinner
		p.hasPin = true
	}
	return p
}

// SetPaused toggles the pause switch. While paused the proxy keeps listening
// but dials over the default route, which is the wired NIC in a dual-NIC setup.
func (p *Proxy) SetPaused(paused bool) {
	p.mu.Lock()
	p.paused = paused
	p.mu.Unlock()
}

// Paused reports the pause switch state.
func (p *Proxy) Paused() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.paused
}

// SetPinner swaps the pinned hotspot adapter (for example after reconnecting).
func (p *Proxy) SetPinner(pinner Pinner) {
	p.mu.Lock()
	p.pinner = pinner
	p.hasPin = pinner.Ready()
	p.mu.Unlock()
}

// SetUpstream swaps the upstream proxy chain.
func (p *Proxy) SetUpstream(upstream Upstream) {
	p.mu.Lock()
	p.upstream = upstream
	p.mu.Unlock()
}

// SetResolver swaps the DNS resolver used for direct pinned dials.
func (p *Proxy) SetResolver(resolver *Resolver) {
	p.mu.Lock()
	p.resolver = resolver
	p.mu.Unlock()
}

// Stats returns a snapshot of traffic counters.
func (p *Proxy) Stats() ProxyStats {
	return ProxyStats{
		Active:    p.active.Load(),
		Total:     p.total.Load(),
		Failed:    p.failed.Load(),
		BytesUp:   p.bytesUp.Load(),
		BytesDown: p.bytesDown.Load(),
	}
}

func (p *Proxy) record(entry LogEntry) {
	p.logMu.Lock()
	defer p.logMu.Unlock()
	capacity := len(p.logs)
	if capacity == 0 {
		return
	}
	if p.logCount < capacity {
		index := (p.logStart + p.logCount) % capacity
		p.logs[index] = entry
		p.logCount++
		return
	}
	p.logs[p.logStart] = entry
	p.logStart = (p.logStart + 1) % capacity
}

// Logs returns the recent connections, newest first.
func (p *Proxy) Logs() []LogEntry {
	p.logMu.Lock()
	defer p.logMu.Unlock()
	result := make([]LogEntry, 0, p.logCount)
	for i := p.logCount - 1; i >= 0; i-- {
		index := (p.logStart + i) % len(p.logs)
		result = append(result, p.logs[index])
	}
	return result
}

// Dial opens a connection to host:port through the configured egress path.
func (p *Proxy) Dial(ctx context.Context, host string, port int) (net.Conn, Trace, error) {
	if port < 1 || port > 65535 {
		return nil, Trace{}, fmt.Errorf("目标端口 %d 无效", port)
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, Trace{}, errors.New("目标主机为空")
	}
	p.mu.RLock()
	paused := p.paused
	pinner := p.pinner
	hasPin := p.hasPin
	upstream := p.upstream
	resolver := p.resolver
	p.mu.RUnlock()

	if paused {
		// The pause switch intentionally lets proxied apps use the default
		// route again, matching "pause" in per-process splitters.
		address, err := p.resolvePlain(ctx, host, port)
		if err != nil {
			return nil, Trace{Mode: ModePaused}, err
		}
		conn, err := p.plain.DialContext(ctx, "tcp4", address)
		return conn, Trace{Mode: ModePaused}, err
	}

	// Loopback targets never touch a NIC, so pinning would break them.
	if isLoopbackHost(host) {
		conn, err := p.plain.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		return conn, Trace{Mode: ModeLoopback}, err
	}

	if upstream.Mode != "" && upstream.Mode != UpstreamNone {
		conn, trace, err := p.dialThroughUpstream(ctx, upstream, pinner, hasPin, host, port)
		return conn, trace, err
	}

	if !hasPin || !pinner.Ready() {
		return nil, Trace{Mode: ModeHotspot}, ErrHotspotUnavailable
	}
	ips, err := resolveTarget(ctx, resolver, host)
	if err != nil {
		return nil, Trace{Mode: ModeHotspot, Adapter: pinner.label()}, err
	}
	trace := Trace{Mode: ModeHotspot, Adapter: pinner.label(), ResolvedIP: ips[0].String()}
	address := net.JoinHostPort(ips[0].String(), strconv.Itoa(port))
	conn, err := pinner.DialPinned(ctx, "tcp4", address)
	if err != nil {
		return nil, trace, err
	}
	return conn, trace, nil
}

func resolveTarget(ctx context.Context, resolver *Resolver, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return []net.IP{v4}, nil
		}
		return nil, errors.New("仅支持 IPv4 目标")
	}
	if resolver == nil {
		return nil, errors.New("DNS 解析器未初始化，无法在绑定热点网卡的同时解析域名")
	}
	return resolver.LookupIPv4(ctx, host)
}

// resolvePlain resolves through the operating system resolver (default route).
func (p *Proxy) resolvePlain(ctx context.Context, host string, port int) (string, error) {
	if ip := net.ParseIP(host); ip != nil {
		return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return "", err
	}
	for _, address := range addresses {
		if v4 := address.IP.To4(); v4 != nil {
			return net.JoinHostPort(v4.String(), strconv.Itoa(port)), nil
		}
	}
	if len(addresses) > 0 {
		return net.JoinHostPort(addresses[0].IP.String(), strconv.Itoa(port)), nil
	}
	return "", fmt.Errorf("无法解析 %s", host)
}

// dialThroughUpstream chains through a local or remote proxy application.
func (p *Proxy) dialThroughUpstream(ctx context.Context, upstream Upstream, pinner Pinner, hasPin bool, host string, port int) (net.Conn, Trace, error) {
	upstreamHost, upstreamPort, err := splitHostPort(upstream.Address)
	if err != nil {
		return nil, Trace{Mode: ModeUpstream}, fmt.Errorf("上游代理地址无效：%w", err)
	}
	trace := Trace{Mode: ModeUpstream, Upstream: upstream.Address}
	var conn net.Conn
	upstreamAddress := net.JoinHostPort(upstreamHost, strconv.Itoa(upstreamPort))
	if isLoopbackHost(upstreamHost) || upstreamHost == "localhost" {
		// The upstream proxy application runs on this machine. Its own egress
		// binding is its responsibility (for example mihomo interface-name).
		conn, err = p.plain.DialContext(ctx, "tcp", upstreamAddress)
	} else if !hasPin || !pinner.Ready() {
		return nil, trace, ErrHotspotUnavailable
	} else {
		trace.Adapter = pinner.label()
		conn, err = pinner.DialPinned(ctx, "tcp4", upstreamAddress)
	}
	if err != nil {
		return nil, trace, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(p.timeout)
	}
	_ = conn.SetDeadline(deadline)
	switch upstream.Mode {
	case UpstreamSOCKS5:
		err = socks5UpstreamHandshake(conn, host, port, upstream.Username, upstream.Password)
	case UpstreamHTTP:
		err = httpUpstreamHandshake(conn, host, port, upstream.Username, upstream.Password)
	default:
		err = fmt.Errorf("不支持的上游代理模式 %q", upstream.Mode)
	}
	if err != nil {
		conn.Close()
		return nil, trace, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, trace, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// beginConnection updates live counters for a handled connection.
func (p *Proxy) beginConnection() {
	p.active.Add(1)
	p.total.Add(1)
}

func (p *Proxy) finishConnection(proto, target string, trace Trace, started time.Time, up, down int64, err error) {
	p.active.Add(-1)
	p.bytesUp.Add(up)
	p.bytesDown.Add(down)
	entry := LogEntry{
		Time:       started,
		Proto:      proto,
		Target:     target,
		Trace:      trace,
		DurationMs: time.Since(started).Milliseconds(),
		BytesUp:    up,
		BytesDown:  down,
	}
	if err != nil {
		p.failed.Add(1)
		entry.Error = err.Error()
	}
	p.record(entry)
}

// relay copies data both ways, propagating half-close so HTTP keep-alive and
// TLS shutdown behave normally.
func relay(client net.Conn, clientReader io.Reader, remote net.Conn) (up, down int64) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		up, _ = io.Copy(remote, clientReader)
		closeWrite(remote)
	}()
	go func() {
		defer wg.Done()
		down, _ = io.Copy(client, remote)
		closeWrite(client)
	}()
	wg.Wait()
	return up, down
}

func closeWrite(conn net.Conn) {
	if closer, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = closer.CloseWrite()
	}
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
