//go:build windows

package split

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
	"unsafe"

	"github.com/Hypostasis-Cat/HypoMux/engine/internal/netbind"
	"golang.org/x/sys/windows"
)

const (
	ifTypeEthernet  = 6
	ifTypeIEEE80211 = 71

	gaaFlags = windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_INCLUDE_GATEWAYS
)

var procSetIPInterfaceEntry = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("SetIpInterfaceEntry")

// ListAdapters enumerates the IP Helper adapter table.
func ListAdapters() ([]Adapter, error) {
	size := uint32(32 * 1024)
	for attempt := 0; attempt < 5; attempt++ {
		buffer := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, gaaFlags, 0, first, &size)
		if err == nil {
			return collectAdapters(first), nil
		}
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		return nil, fmt.Errorf("枚举网卡失败：%w", err)
	}
	return nil, errors.New("枚举网卡失败：适配器表过大")
}

func collectAdapters(first *windows.IpAdapterAddresses) []Adapter {
	result := make([]Adapter, 0, 8)
	for info := first; info != nil; info = info.Next {
		adapter := Adapter{
			Name:        windows.UTF16PtrToString(info.FriendlyName),
			Description: windows.UTF16PtrToString(info.Description),
			IfIndex:     int(info.IfIndex),
			IPv6IfIndex: int(info.Ipv6IfIndex),
			Up:          info.OperStatus == windows.IfOperStatusUp,
			SpeedMbps:   info.TransmitLinkSpeed / 1_000_000,
			Metric:      int(info.Ipv4Metric),
		}
		if info.AdapterName != nil {
			adapter.ID = windows.BytePtrToString(info.AdapterName)
		}
		if adapter.ID == "" {
			adapter.ID = adapter.Name
		}
		switch info.IfType {
		case ifTypeEthernet:
			adapter.Type = AdapterEthernet
		case ifTypeIEEE80211:
			adapter.Type = AdapterWiFi
		default:
			adapter.Type = AdapterOther
		}
		if length := info.PhysicalAddressLength; length > 0 && int(length) <= len(info.PhysicalAddress) {
			adapter.Hardware = formatHardware(info.PhysicalAddress[:length])
		}
		adapter.Virtual = looksVirtual(adapter.Name, adapter.Description)

		for unicast := info.FirstUnicastAddress; unicast != nil; unicast = unicast.Next {
			ip := unicast.Address.IP()
			if ip == nil {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				if adapter.IPv4 == "" && !v4.IsLinkLocalUnicast() {
					adapter.IPv4 = v4.String()
					adapter.Prefix = int(unicast.OnLinkPrefixLength)
				}
				continue
			}
			if adapter.IPv6 == "" && ip.IsGlobalUnicast() && !ip.IsLinkLocalUnicast() {
				adapter.IPv6 = ip.String()
			}
		}
		for dns := info.FirstDnsServerAddress; dns != nil; dns = dns.Next {
			if ip := dns.Address.IP(); ip != nil && !ip.IsUnspecified() && !isPlaceholderDNS(ip) {
				adapter.DNS = appendUnique(adapter.DNS, ip.String())
			}
		}
		for gateway := info.FirstGatewayAddress; gateway != nil; gateway = gateway.Next {
			if ip := gateway.Address.IP(); ip != nil && !ip.IsUnspecified() {
				adapter.Gateways = appendUnique(adapter.Gateways, ip.String())
			}
		}
		if metric, auto, err := ipv4InterfaceMetric(adapter.IfIndex); err == nil {
			adapter.Metric = metric
			adapter.AutoMetric = auto
		}
		result = append(result, adapter)
	}
	return result
}

// isPlaceholderDNS filters the site-local placeholders Windows reports
// (fec0:0:0:ffff::1..3) for adapters that have no real DNS servers.
func isPlaceholderDNS(ip net.IP) bool {
	return ip.To4() == nil && strings.HasPrefix(strings.ToLower(ip.String()), "fec0:0:0:ffff::")
}

func appendUnique(list []string, value string) []string {
	for _, existing := range list {
		if existing == value {
			return list
		}
	}
	return append(list, value)
}

func formatHardware(address []byte) string {
	if len(address) == 0 {
		return ""
	}
	parts := make([]string, 0, len(address))
	for _, b := range address {
		parts = append(parts, hex.EncodeToString([]byte{b}))
	}
	return strings.ToUpper(strings.Join(parts, ":"))
}

var virtualMarkers = []string{
	"virtual", "vmware", "virtualbox", "hyper-v", "vethernet", "loopback", "bluetooth",
	"tap-windows", "wintun", "wireguard", "zerotier", "tailscale", "wsl", "docker",
	"npcap", "sangfor", "easyconnect", "clash", "mihomo", "sing-box", "openvpn",
	"anyconnect", "fortinet", "fortissl", "radmin", "hamachi", "oray", "sunlogin",
	"wifi direct", "wi-fi direct", "meta", "tunnel", "vpn", "teredo", "isatap", "pseudo",
}

func looksVirtual(name, description string) bool {
	text := strings.ToLower(name + " " + description)
	for _, marker := range virtualMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func ipv4InterfaceMetric(ifIndex int) (int, bool, error) {
	row := windows.MibIpInterfaceRow{Family: windows.AF_INET, InterfaceIndex: uint32(ifIndex)}
	if err := windows.GetIpInterfaceEntry(&row); err != nil {
		return 0, false, err
	}
	return int(row.Metric), row.UseAutomaticMetric != 0, nil
}

// IPv4Metric reads the current IPv4 interface metric and whether Windows
// assigns it automatically.
func IPv4Metric(ifIndex int) (int, bool, error) { return ipv4InterfaceMetric(ifIndex) }

// SetIPv4Metric writes the IPv4 interface metric. When auto is true Windows
// takes over the metric again (the explicit value is ignored).
func SetIPv4Metric(ifIndex int, metric int, auto bool) error {
	if ifIndex <= 0 {
		return errors.New("无效的网卡索引")
	}
	if !auto && (metric < 1 || metric > 9999) {
		return errors.New("跃点数必须在 1-9999 之间")
	}
	row := windows.MibIpInterfaceRow{Family: windows.AF_INET, InterfaceIndex: uint32(ifIndex)}
	if err := windows.GetIpInterfaceEntry(&row); err != nil {
		return fmt.Errorf("读取网卡跃点数失败：%w", err)
	}
	if auto {
		row.UseAutomaticMetric = 1
	} else {
		row.UseAutomaticMetric = 0
		row.Metric = uint32(metric)
	}
	status, _, callErr := procSetIPInterfaceEntry.Call(uintptr(unsafe.Pointer(&row)))
	if status != 0 {
		return fmt.Errorf("设置网卡跃点数失败（错误码 %d，需要管理员权限）：%v", status, callErr)
	}
	return nil
}

// IsElevated reports whether the current process holds an administrator token.
func IsElevated() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

// InterfaceCounters returns the 64-bit octet counters of an interface.
func InterfaceCounters(ifIndex int) (rx uint64, tx uint64, err error) {
	row := windows.MibIfRow2{InterfaceIndex: uint32(ifIndex)}
	if err := windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row); err != nil {
		return 0, 0, err
	}
	return row.InOctets, row.OutOctets, nil
}

// pinnedDialer builds a dialer whose socket is bound to the hotspot adapter:
// the source address is the adapter's own IPv4/IPv6 address and IP_UNICAST_IF
// forces the route lookup to use that interface. Packets therefore leave the
// wireless NIC even while the wired NIC owns the default route.
func (p Pinner) pinnedDialer(timeout time.Duration, ipv6 bool, udp bool) (*net.Dialer, error) {
	if ipv6 {
		if p.IPv6 == nil || p.IPv6IfIndex <= 0 {
			return nil, errors.New("热点网卡没有可用的 IPv6 地址")
		}
		dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: netbind.Interface(p.IPv6IfIndex, true)}
		if udp {
			dialer.LocalAddr = &net.UDPAddr{IP: p.IPv6}
		} else {
			dialer.LocalAddr = &net.TCPAddr{IP: p.IPv6}
		}
		return dialer, nil
	}
	if !p.Ready() {
		return nil, ErrHotspotUnavailable
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: netbind.Interface(p.IfIndex, false)}
	if udp {
		dialer.LocalAddr = &net.UDPAddr{IP: p.IPv4}
	} else {
		dialer.LocalAddr = &net.TCPAddr{IP: p.IPv4}
	}
	return dialer, nil
}

// dialPinned opens a TCP or UDP socket pinned to the hotspot adapter.
func (p Pinner) dialPinned(ctx context.Context, network, address string) (net.Conn, error) {
	ipv6 := strings.HasSuffix(network, "6")
	udp := strings.HasPrefix(network, "udp")
	dialer, err := p.pinnedDialer(30*time.Second, ipv6, udp)
	if err != nil {
		return nil, err
	}
	return dialer.DialContext(ctx, network, address)
}

// DialPinned dials through the hotspot adapter only. It never falls back to
// the default route.
func (p Pinner) DialPinned(ctx context.Context, network, address string) (net.Conn, error) {
	return p.dialPinned(ctx, network, address)
}
