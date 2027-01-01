package split

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type fakeDNS struct {
	udp        net.PacketConn
	tcp        net.Listener
	udpQueries atomic.Int32
	tcpQueries atomic.Int32
	truncate   bool
	ttl        uint32
	answer     [4]byte
}

func startFakeDNS(t *testing.T, answer [4]byte, truncate bool) *fakeDNS {
	t.Helper()
	server := &fakeDNS{truncate: truncate, ttl: 120, answer: answer}
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	// DNS serves UDP and TCP on the same port; bind TCP to the UDP port so the
	// resolver's TCP fallback reaches the same fake server.
	tcpPort := udp.LocalAddr().(*net.UDPAddr).Port
	tcp, err := net.Listen("tcp4", "127.0.0.1:"+itoa(tcpPort))
	if err != nil {
		udp.Close()
		t.Fatalf("listen tcp on dns port: %v", err)
	}
	server.udp, server.tcp = udp, tcp
	go server.serveUDP()
	go server.serveTCP()
	t.Cleanup(func() { udp.Close(); tcp.Close() })
	return server
}

func (s *fakeDNS) reply(query []byte, truncate bool) []byte {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil {
		return nil
	}
	questions, err := parser.AllQuestions()
	if err != nil || len(questions) == 0 {
		return nil
	}
	question := questions[0]
	name := question.Name.String()
	message := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 header.ID,
			Response:           true,
			RecursionDesired:   header.RecursionDesired,
			RecursionAvailable: true,
			Truncated:          truncate,
		},
		Questions: questions,
	}
	if truncate {
		packed, _ := message.Pack()
		return packed
	}
	if strings.HasPrefix(strings.ToLower(name), "example.") || strings.HasPrefix(strings.ToLower(name), "truncated.") {
		message.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: s.ttl},
			Body:   &dnsmessage.AResource{A: s.answer},
		}}
	} else {
		message.Header.RCode = dnsmessage.RCodeNameError
	}
	packed, _ := message.Pack()
	return packed
}

func (s *fakeDNS) serveUDP() {
	buffer := make([]byte, 1500)
	for {
		n, peer, err := s.udp.ReadFrom(buffer)
		if err != nil {
			return
		}
		s.udpQueries.Add(1)
		if reply := s.reply(buffer[:n], s.truncate); reply != nil {
			_, _ = s.udp.WriteTo(reply, peer)
		}
	}
}

func (s *fakeDNS) serveTCP() {
	for {
		conn, err := s.tcp.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			var length [2]byte
			if _, err := io.ReadFull(conn, length[:]); err != nil {
				return
			}
			query := make([]byte, int(binary.BigEndian.Uint16(length[:])))
			if _, err := io.ReadFull(conn, query); err != nil {
				return
			}
			s.tcpQueries.Add(1)
			reply := s.reply(query, false)
			if reply == nil {
				return
			}
			framed := make([]byte, 2+len(reply))
			binary.BigEndian.PutUint16(framed[:2], uint16(len(reply)))
			copy(framed[2:], reply)
			_, _ = conn.Write(framed)
		}(conn)
	}
}

func TestResolverLookupCachesAnswers(t *testing.T) {
	server := startFakeDNS(t, [4]byte{93, 184, 216, 34}, false)
	resolver := NewResolver([]string{server.udp.LocalAddr().String()}, (&net.Dialer{}).DialContext)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ips, err := resolver.LookupIPv4(ctx, "example.test")
	if err != nil {
		t.Fatalf("LookupIPv4: %v", err)
	}
	if len(ips) != 1 || ips[0].String() != "93.184.216.34" {
		t.Fatalf("unexpected answer: %v", ips)
	}
	if _, err := resolver.LookupIPv4(ctx, "EXAMPLE.test."); err != nil {
		t.Fatalf("cached lookup failed: %v", err)
	}
	if got := server.udpQueries.Load(); got != 1 {
		t.Fatalf("second lookup should be cached, server saw %d queries", got)
	}

	if _, err := resolver.LookupIPv4(ctx, "missing.test"); err == nil {
		t.Fatalf("NXDOMAIN must return an error")
	}
}

func TestResolverFallsBackToTCPWhenTruncated(t *testing.T) {
	server := startFakeDNS(t, [4]byte{10, 1, 2, 3}, true)
	resolver := NewResolver([]string{server.udp.LocalAddr().String()}, (&net.Dialer{}).DialContext)
	ips, err := resolver.LookupIPv4(context.Background(), "truncated.test")
	if err != nil {
		t.Fatalf("LookupIPv4: %v", err)
	}
	if ips[0].String() != "10.1.2.3" {
		t.Fatalf("unexpected answer: %v", ips)
	}
	if server.udpQueries.Load() == 0 || server.tcpQueries.Load() == 0 {
		t.Fatalf("expected UDP then TCP query, got udp=%d tcp=%d", server.udpQueries.Load(), server.tcpQueries.Load())
	}
}

func TestResolverLiteralAndMissingServers(t *testing.T) {
	resolver := NewResolver(nil, (&net.Dialer{}).DialContext)
	ips, err := resolver.LookupIPv4(context.Background(), "192.0.2.7")
	if err != nil || len(ips) != 1 || ips[0].String() != "192.0.2.7" {
		t.Fatalf("literal IP lookup failed: %v %v", ips, err)
	}
	if _, err := resolver.LookupIPv4(context.Background(), "example.test"); err == nil {
		t.Fatalf("lookup without DNS servers must fail instead of leaking to system DNS")
	}
}

func TestNewResolverNormalizesServerAddresses(t *testing.T) {
	resolver := NewResolver([]string{" 1.1.1.1 ", "8.8.8.8:5353", ""}, nil)
	if resolver.ServerCount() != 2 || resolver.servers[0] != "1.1.1.1:53" || resolver.servers[1] != "8.8.8.8:5353" {
		t.Fatalf("servers not normalized: %v", resolver.servers)
	}
}
