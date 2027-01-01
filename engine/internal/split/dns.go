package split

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// PacketDialer opens a UDP or TCP socket for DNS queries. In production it is
// the pinned hotspot dialer; tests inject a loopback dialer.
type PacketDialer func(ctx context.Context, network, address string) (net.Conn, error)

type cacheEntry struct {
	ips     []net.IP
	expires time.Time
}

// Resolver performs A-record lookups through explicit DNS servers using a
// caller-supplied dialer, so lookups can be pinned to the hotspot adapter
// instead of silently using the wired adapter's system resolver.
type Resolver struct {
	servers []string
	dial    PacketDialer
	timeout time.Duration
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]cacheEntry
}

// NewResolver creates a resolver. servers may be "1.1.1.1" or "1.1.1.1:53".
func NewResolver(servers []string, dial PacketDialer) *Resolver {
	cleaned := make([]string, 0, len(servers))
	for _, server := range servers {
		server = strings.TrimSpace(server)
		if server == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(server); err != nil {
			server = net.JoinHostPort(server, "53")
		}
		cleaned = append(cleaned, server)
	}
	return &Resolver{
		servers: cleaned,
		dial:    dial,
		timeout: 4 * time.Second,
		now:     time.Now,
		cache:   map[string]cacheEntry{},
	}
}

// ServerCount reports how many DNS servers are configured.
func (r *Resolver) ServerCount() int { return len(r.servers) }

// LookupIPv4 resolves host to IPv4 addresses, caching answers for their TTL.
func (r *Resolver) LookupIPv4(ctx context.Context, host string) ([]net.IP, error) {
	host = strings.TrimSuffix(strings.TrimSpace(host), ".")
	if host == "" {
		return nil, errors.New("主机名为空")
	}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return []net.IP{v4}, nil
		}
		return nil, fmt.Errorf("%s 不是 IPv4 地址", host)
	}
	key := strings.ToLower(host)
	r.mu.Lock()
	if entry, ok := r.cache[key]; ok && r.now().Before(entry.expires) {
		ips := append([]net.IP(nil), entry.ips...)
		r.mu.Unlock()
		return ips, nil
	}
	r.mu.Unlock()

	if len(r.servers) == 0 {
		return nil, errors.New("没有可用的 DNS 服务器（热点网卡未下发 DNS，且未配置静态 DNS）")
	}
	if r.dial == nil {
		return nil, errors.New("DNS 拨号器未初始化")
	}
	var lastErr error
	for _, server := range r.servers {
		ips, ttl, err := r.query(ctx, server, host)
		if err != nil {
			lastErr = err
			continue
		}
		r.mu.Lock()
		r.cache[key] = cacheEntry{ips: append([]net.IP(nil), ips...), expires: r.now().Add(ttl)}
		r.mu.Unlock()
		return ips, nil
	}
	return nil, fmt.Errorf("解析 %s 失败：%w", host, lastErr)
}

func (r *Resolver) query(ctx context.Context, server, host string) ([]net.IP, time.Duration, error) {
	fqdn := host + "."
	if len(fqdn) > 253 {
		return nil, 0, errors.New("主机名过长")
	}
	name, err := dnsmessage.NewName(fqdn)
	if err != nil {
		return nil, 0, err
	}
	message := dnsmessage.Message{
		Header: dnsmessage.Header{ID: uint16(rand.Uint32()), RecursionDesired: true},
		Questions: []dnsmessage.Question{{
			Name:  name,
			Type:  dnsmessage.TypeA,
			Class: dnsmessage.ClassINET,
		}},
	}
	packet, err := message.Pack()
	if err != nil {
		return nil, 0, err
	}

	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	conn, err := r.dial(ctx, "udp4", server)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(packet); err != nil {
		return nil, 0, err
	}
	response := make([]byte, 4096)
	n, err := conn.Read(response)
	if err != nil {
		return nil, 0, err
	}
	reply, err := parseDNSReply(response[:n], message.Header.ID)
	if err != nil {
		return nil, 0, err
	}
	if reply.truncated {
		return r.queryTCP(ctx, server, packet, message.Header.ID)
	}
	if len(reply.ips) == 0 {
		return nil, 0, fmt.Errorf("DNS 未返回 A 记录（rcode=%d）", reply.rcode)
	}
	return reply.ips, reply.ttl, nil
}

func (r *Resolver) queryTCP(ctx context.Context, server string, packet []byte, id uint16) ([]net.IP, time.Duration, error) {
	conn, err := r.dial(ctx, "tcp4", server)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	framed := make([]byte, 2+len(packet))
	binary.BigEndian.PutUint16(framed[:2], uint16(len(packet)))
	copy(framed[2:], packet)
	if _, err := conn.Write(framed); err != nil {
		return nil, 0, err
	}
	var length [2]byte
	if _, err := io.ReadFull(conn, length[:]); err != nil {
		return nil, 0, err
	}
	response := make([]byte, int(binary.BigEndian.Uint16(length[:])))
	if _, err := io.ReadFull(conn, response); err != nil {
		return nil, 0, err
	}
	reply, err := parseDNSReply(response, id)
	if err != nil {
		return nil, 0, err
	}
	if len(reply.ips) == 0 {
		return nil, 0, fmt.Errorf("DNS 未返回 A 记录（rcode=%d）", reply.rcode)
	}
	return reply.ips, reply.ttl, nil
}

type dnsReply struct {
	ips       []net.IP
	ttl       time.Duration
	rcode     dnsmessage.RCode
	truncated bool
}

func parseDNSReply(raw []byte, id uint16) (dnsReply, error) {
	var parser dnsmessage.Parser
	header, err := parser.Start(raw)
	if err != nil {
		return dnsReply{}, err
	}
	if header.ID != id {
		return dnsReply{}, errors.New("DNS 应答 ID 不匹配")
	}
	reply := dnsReply{rcode: header.RCode, truncated: header.Truncated}
	if header.RCode != dnsmessage.RCodeSuccess {
		return reply, nil
	}
	if err := parser.SkipAllQuestions(); err != nil {
		return dnsReply{}, err
	}
	minTTL := uint32(0)
	for {
		section, err := parser.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}
		if err != nil {
			return dnsReply{}, err
		}
		switch section.Type {
		case dnsmessage.TypeA:
			resource, err := parser.AResource()
			if err != nil {
				return dnsReply{}, err
			}
			reply.ips = append(reply.ips, net.IPv4(resource.A[0], resource.A[1], resource.A[2], resource.A[3]).To4())
			if minTTL == 0 || section.TTL < minTTL {
				minTTL = section.TTL
			}
		case dnsmessage.TypeCNAME:
			if _, err := parser.CNAMEResource(); err != nil {
				return dnsReply{}, err
			}
		default:
			if err := parser.SkipAnswer(); err != nil {
				return dnsReply{}, err
			}
		}
	}
	ttl := time.Duration(minTTL) * time.Second
	if ttl < 30*time.Second {
		ttl = 30 * time.Second
	}
	if ttl > 10*time.Minute {
		ttl = 10 * time.Minute
	}
	reply.ttl = ttl
	return reply, nil
}
