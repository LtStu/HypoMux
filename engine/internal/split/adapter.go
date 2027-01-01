package split

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// Adapter is a snapshot of an operating-system network interface with the
// fields the split chain needs: addressing, DNS, metric and type.
type Adapter struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	IfIndex     int      `json:"if_index"`
	IPv6IfIndex int      `json:"ipv6_if_index,omitempty"`
	Type        string   `json:"type"`
	Up          bool     `json:"up"`
	IPv4        string   `json:"ipv4,omitempty"`
	Prefix      int      `json:"prefix,omitempty"`
	IPv6        string   `json:"ipv6,omitempty"`
	Gateways    []string `json:"gateways,omitempty"`
	DNS         []string `json:"dns,omitempty"`
	Metric      int      `json:"metric"`
	AutoMetric  bool     `json:"auto_metric"`
	SpeedMbps   uint64   `json:"speed_mbps,omitempty"`
	Hardware    string   `json:"hardware,omitempty"`
	Virtual     bool     `json:"virtual,omitempty"`
}

// Type constants returned by the platform enumeration.
const (
	AdapterEthernet = "ethernet"
	AdapterWiFi     = "wifi"
	AdapterOther    = "other"
)

// FindAdapter looks an adapter up by ID, falling back to its display name so
// hand-edited configurations keep working.
func FindAdapter(adapters []Adapter, id string) (Adapter, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Adapter{}, false
	}
	for _, adapter := range adapters {
		if adapter.ID == id {
			return adapter, true
		}
	}
	for _, adapter := range adapters {
		if strings.EqualFold(adapter.Name, id) {
			return adapter, true
		}
	}
	return Adapter{}, false
}

var (
	// ErrHotspotUnavailable means the configured hotspot adapter is missing or
	// has no usable address. The split proxy refuses to dial instead of
	// falling back to the default route (the wired campus network).
	ErrHotspotUnavailable = errors.New("热点网卡未连接或没有可用的 IPv4 地址，已阻止回退到有线网络")
	// ErrUnsupportedPlatform is returned by the non-Windows stubs.
	ErrUnsupportedPlatform = errors.New("当前平台不支持网卡绑定与优先级调整")
)

// Pinner describes how outbound sockets are bound to one adapter.
type Pinner struct {
	AdapterID   string
	AdapterName string
	IfIndex     int
	IPv6IfIndex int
	IPv4        net.IP
	IPv6        net.IP
}

// NewPinner builds a pinner from an enumerated adapter.
func NewPinner(adapter Adapter) Pinner {
	p := Pinner{
		AdapterID:   adapter.ID,
		AdapterName: adapter.Name,
		IfIndex:     adapter.IfIndex,
		IPv6IfIndex: adapter.IPv6IfIndex,
	}
	if ip := net.ParseIP(adapter.IPv4); ip != nil && ip.To4() != nil {
		p.IPv4 = ip.To4()
	}
	if ip := net.ParseIP(adapter.IPv6); ip != nil && ip.To4() == nil {
		p.IPv6 = ip
	}
	return p
}

// Ready reports whether IPv4 traffic can be pinned to the adapter.
func (p Pinner) Ready() bool { return p.IfIndex > 0 && p.IPv4 != nil }

// label returns a human-readable adapter name for logs.
func (p Pinner) label() string {
	if p.AdapterName != "" {
		return p.AdapterName
	}
	if p.AdapterID != "" {
		return p.AdapterID
	}
	return fmt.Sprintf("if%d", p.IfIndex)
}
