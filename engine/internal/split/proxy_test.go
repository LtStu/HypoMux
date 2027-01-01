package split

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(conn)
		}
	}()
	return listener.Addr().String()
}

func startProxyServer(t *testing.T, proxy *Proxy) (Endpoints, *Server) {
	t.Helper()
	server := NewServer(proxy)
	endpoints, err := server.Start("127.0.0.1", 0, 0)
	if err != nil {
		t.Fatalf("start proxy server: %v", err)
	}
	t.Cleanup(server.Stop)
	return endpoints, server
}

// socks5Handshake performs a no-auth SOCKS5 CONNECT and returns the socket and
// the reply code.
func socks5Handshake(t *testing.T, proxyAddress, host string, port int, useIP bool) (net.Conn, byte) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddress, 3*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("write greeting: %v", err)
	}
	method := make([]byte, 2)
	if _, err := io.ReadFull(conn, method); err != nil || method[0] != 0x05 || method[1] != 0x00 {
		t.Fatalf("unexpected method reply: %v %v", method, err)
	}
	request := []byte{0x05, 0x01, 0x00}
	if useIP {
		ip := net.ParseIP(host).To4()
		request = append(request, 0x01)
		request = append(request, ip...)
	} else {
		request = append(request, 0x03, byte(len(host)))
		request = append(request, host...)
	}
	request = append(request, byte(port>>8), byte(port))
	if _, err := conn.Write(request); err != nil {
		t.Fatalf("write request: %v", err)
	}
	header := make([]byte, 4)
	if _, err := io.ReadFull(conn, header); err != nil {
		t.Fatalf("read reply header: %v", err)
	}
	if header[3] == 0x01 {
		bound := make([]byte, 6)
		if _, err := io.ReadFull(conn, bound); err != nil {
			t.Fatalf("read bound address: %v", err)
		}
	}
	return conn, header[1]
}

func waitForLog(t *testing.T, proxy *Proxy, count int) []LogEntry {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		logs := proxy.Logs()
		if len(logs) >= count {
			return logs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d log entries, got %d", count, len(proxy.Logs()))
	return nil
}

func TestSOCKS5RelaysLoopbackAndRecordsTrace(t *testing.T) {
	echo := startEchoServer(t)
	host, portText, _ := net.SplitHostPort(echo)
	var port int
	for _, ch := range portText {
		port = port*10 + int(ch-'0')
	}
	proxy := NewProxy(ProxyOptions{})
	endpoints, _ := startProxyServer(t, proxy)

	conn, code := socks5Handshake(t, endpoints.SOCKS, host, port, true)
	if code != socksRepSuccess {
		t.Fatalf("CONNECT failed with reply 0x%02x", code)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buffer := make([]byte, 4)
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "ping" {
		t.Fatalf("echo failed: %q %v", buffer, err)
	}
	_ = conn.Close()

	logs := waitForLog(t, proxy, 1)
	entry := logs[0]
	if entry.Proto != "socks5" || entry.Target != echo || entry.Mode != ModeLoopback {
		t.Fatalf("unexpected log entry: %+v", entry)
	}
	if entry.Error != "" || entry.BytesUp < 4 || entry.BytesDown < 4 {
		t.Fatalf("unexpected counters: %+v", entry)
	}
	stats := proxy.Stats()
	if stats.Total != 1 || stats.BytesDown < 4 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	deadline := time.Now().Add(2 * time.Second)
	for proxy.Stats().Active != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if active := proxy.Stats().Active; active != 0 {
		t.Fatalf("active counter leaked: %d", active)
	}
}

func TestSOCKS5KillSwitchWhenHotspotUnavailable(t *testing.T) {
	proxy := NewProxy(ProxyOptions{}) // no pinner, not paused, no upstream
	endpoints, _ := startProxyServer(t, proxy)
	conn, code := socks5Handshake(t, endpoints.SOCKS, "example.test", 80, false)
	_ = conn.Close()
	if code != socksRepNetworkUnreach {
		t.Fatalf("expected network-unreachable reply for missing hotspot, got 0x%02x", code)
	}
	logs := waitForLog(t, proxy, 1)
	if logs[0].Error == "" || logs[0].Mode != ModeHotspot {
		t.Fatalf("expected failed hotspot mode entry, got %+v", logs[0])
	}
	if !strings.Contains(logs[0].Error, "热点网卡") {
		t.Fatalf("error should explain the kill switch: %s", logs[0].Error)
	}
}

func TestPausedModeUsesDefaultRoute(t *testing.T) {
	echo := startEchoServer(t)
	_, portText, _ := net.SplitHostPort(echo)
	var port int
	for _, ch := range portText {
		port = port*10 + int(ch-'0')
	}
	proxy := NewProxy(ProxyOptions{Paused: true})
	endpoints, _ := startProxyServer(t, proxy)
	conn, code := socks5Handshake(t, endpoints.SOCKS, "localhost", port, false)
	if code != socksRepSuccess {
		t.Fatalf("paused CONNECT failed: 0x%02x", code)
	}
	_, _ = conn.Write([]byte("abc"))
	buffer := make([]byte, 3)
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "abc" {
		t.Fatalf("echo through paused proxy failed: %v", err)
	}
	_ = conn.Close()
	logs := waitForLog(t, proxy, 1)
	if logs[0].Mode != ModePaused {
		t.Fatalf("expected paused trace, got %+v", logs[0])
	}
}

func TestHTTPProxyCONNECTAndPlainForward(t *testing.T) {
	echo := startEchoServer(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello via proxy: "+r.URL.Path)
	}))
	defer target.Close()
	targetAddr := strings.TrimPrefix(target.URL, "http://")

	proxy := NewProxy(ProxyOptions{})
	endpoints, _ := startProxyServer(t, proxy)

	// CONNECT tunnel to the echo server.
	tunnel, err := net.Dial("tcp", endpoints.HTTP)
	if err != nil {
		t.Fatalf("dial http proxy: %v", err)
	}
	_, _ = io.WriteString(tunnel, "CONNECT "+echo+" HTTP/1.1\r\nHost: "+echo+"\r\n\r\n")
	reader := bufio.NewReader(tunnel)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("CONNECT failed: %v %+v", err, response)
	}
	_, _ = tunnel.Write([]byte("tunnel"))
	buffer := make([]byte, 6)
	if _, err := io.ReadFull(reader, buffer); err != nil || string(buffer) != "tunnel" {
		t.Fatalf("tunnel echo failed: %q %v", buffer, err)
	}
	_ = tunnel.Close()

	// Plain absolute-form request.
	plain, err := net.Dial("tcp", endpoints.HTTP)
	if err != nil {
		t.Fatalf("dial http proxy: %v", err)
	}
	_, _ = io.WriteString(plain, "GET http://"+targetAddr+"/path?q=1 HTTP/1.1\r\nHost: "+targetAddr+"\r\nProxy-Connection: keep-alive\r\n\r\n")
	plainReader := bufio.NewReader(plain)
	plainResponse, err := http.ReadResponse(plainReader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read plain response: %v", err)
	}
	body, _ := io.ReadAll(plainResponse.Body)
	if string(body) != "hello via proxy: /path" {
		t.Fatalf("unexpected plain response: %q (status %d)", body, plainResponse.StatusCode)
	}
	_ = plain.Close()

	logs := waitForLog(t, proxy, 2)
	seenConnect, seenPlain := false, false
	for _, entry := range logs {
		if entry.Proto != "http" || entry.Error != "" {
			t.Fatalf("unexpected http log entry: %+v", entry)
		}
		if entry.Target == echo {
			seenConnect = true
		}
		if strings.HasPrefix(entry.Target, targetAddr) {
			seenPlain = true
		}
	}
	if !seenConnect || !seenPlain {
		t.Fatalf("missing log entries: %+v", logs)
	}
}

// fakeSOCKSUpstream is a minimal SOCKS5 server that records the requested
// host and always connects to a fixed echo target.
type fakeSOCKSUpstream struct {
	listener   net.Listener
	username   string
	password   string
	mu         sync.Mutex
	requested  []string
	fixedTarget string
}

func startFakeSOCKSUpstream(t *testing.T, fixedTarget, username, password string) *fakeSOCKSUpstream {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream: %v", err)
	}
	fake := &fakeSOCKSUpstream{listener: listener, username: username, password: password, fixedTarget: fixedTarget}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fake.handle(conn)
		}
	}()
	return fake
}

func (f *fakeSOCKSUpstream) Addr() string { return f.listener.Addr().String() }

func (f *fakeSOCKSUpstream) handle(conn net.Conn) {
	defer conn.Close()
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	needAuth := f.username != ""
	if needAuth {
		hasUserPass := false
		for _, m := range methods {
			if m == 0x02 {
				hasUserPass = true
			}
		}
		if !hasUserPass {
			_, _ = conn.Write([]byte{0x05, 0xFF})
			return
		}
		_, _ = conn.Write([]byte{0x05, 0x02})
		authHeader := make([]byte, 2)
		if _, err := io.ReadFull(conn, authHeader); err != nil {
			return
		}
		user := make([]byte, int(authHeader[1]))
		if _, err := io.ReadFull(conn, user); err != nil {
			return
		}
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return
		}
		pass := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, pass); err != nil {
			return
		}
		if string(user) != f.username || string(pass) != f.password {
			_, _ = conn.Write([]byte{0x01, 0x01})
			return
		}
		_, _ = conn.Write([]byte{0x01, 0x00})
	} else {
		_, _ = conn.Write([]byte{0x05, 0x00})
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(conn, request); err != nil {
		return
	}
	host, err := readSOCKSAddress(conn, request[3])
	if err != nil {
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBytes); err != nil {
		return
	}
	f.mu.Lock()
	f.requested = append(f.requested, net.JoinHostPort(host, itoa(int(binary.BigEndian.Uint16(portBytes)))))
	f.mu.Unlock()
	target, err := net.Dial("tcp4", f.fixedTarget)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer target.Close()
	_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(target, conn) }()
	go func() { defer wg.Done(); _, _ = io.Copy(conn, target) }()
	wg.Wait()
}

func (f *fakeSOCKSUpstream) lastRequest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requested) == 0 {
		return ""
	}
	return f.requested[len(f.requested)-1]
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func TestUpstreamSOCKS5ChainUsesRemoteDNSAndAuth(t *testing.T) {
	echo := startEchoServer(t)
	upstream := startFakeSOCKSUpstream(t, echo, "alice", "secret")
	proxy := NewProxy(ProxyOptions{Upstream: Upstream{Mode: UpstreamSOCKS5, Address: upstream.Addr(), Username: "alice", Password: "secret"}})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, trace, err := proxy.Dial(ctx, "example.test", 443)
	if err != nil {
		t.Fatalf("Dial through upstream: %v", err)
	}
	if trace.Mode != ModeUpstream || trace.Upstream != upstream.Addr() || trace.Adapter != "" {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	if _, err := conn.Write([]byte("chain")); err != nil {
		t.Fatalf("write: %v", err)
	}
	buffer := make([]byte, 5)
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "chain" {
		t.Fatalf("echo through chain failed: %q %v", buffer, err)
	}
	_ = conn.Close()
	if got := upstream.lastRequest(); got != "example.test:443" {
		t.Fatalf("upstream should receive the hostname for remote DNS, got %q", got)
	}

	// Wrong password must fail the handshake.
	bad := NewProxy(ProxyOptions{Upstream: Upstream{Mode: UpstreamSOCKS5, Address: upstream.Addr(), Username: "alice", Password: "wrong"}})
	if _, _, err := bad.Dial(ctx, "example.test", 443); err == nil {
		t.Fatalf("wrong credentials must fail")
	}
	// Missing credentials must also fail.
	missing := NewProxy(ProxyOptions{Upstream: Upstream{Mode: UpstreamSOCKS5, Address: upstream.Addr()}})
	if _, _, err := missing.Dial(ctx, "example.test", 443); err == nil {
		t.Fatalf("missing credentials must fail")
	}
}

func TestUpstreamHTTPConnectChain(t *testing.T) {
	echo := startEchoServer(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen upstream http: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	var mu sync.Mutex
	var requests []string
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil {
					return
				}
				mu.Lock()
				requests = append(requests, request.Method+" "+request.Host)
				mu.Unlock()
				target, err := net.Dial("tcp4", echo)
				if err != nil {
					return
				}
				defer target.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				go io.Copy(target, reader)
				_, _ = io.Copy(conn, target)
			}(conn)
		}
	}()

	proxy := NewProxy(ProxyOptions{Upstream: Upstream{Mode: UpstreamHTTP, Address: listener.Addr().String(), Username: "u", Password: "p"}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, trace, err := proxy.Dial(ctx, "example.test", 8080)
	if err != nil {
		t.Fatalf("Dial through http upstream: %v", err)
	}
	defer conn.Close()
	if trace.Mode != ModeUpstream {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	_, _ = conn.Write([]byte("http-chain"))
	buffer := make([]byte, len("http-chain"))
	if _, err := io.ReadFull(conn, buffer); err != nil || string(buffer) != "http-chain" {
		t.Fatalf("echo through http chain failed: %q %v", buffer, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 || requests[0] != "CONNECT example.test:8080" {
		t.Fatalf("unexpected upstream requests: %v", requests)
	}
}
