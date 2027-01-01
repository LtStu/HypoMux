package split

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HandleHTTP serves one HTTP proxy connection: CONNECT tunnels (HTTPS and
// WebSocket) and absolute-form plain HTTP requests.
func (p *Proxy) HandleHTTP(ctx context.Context, conn net.Conn) {
	started := time.Now()
	p.beginConnection()
	var trace Trace
	target := ""
	var up, down int64
	err := func() error {
		_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
		reader := bufio.NewReader(conn)
		request, err := http.ReadRequest(reader)
		if err != nil {
			return fmt.Errorf("读取 HTTP 代理请求失败：%w", err)
		}
		if request.Method == http.MethodConnect {
			host, portText, splitErr := net.SplitHostPort(request.Host)
			if splitErr != nil {
				host = request.Host
				portText = "443"
			}
			port, convErr := strconv.Atoi(portText)
			if convErr != nil || port < 1 || port > 65535 {
				writeHTTPError(conn, http.StatusBadRequest, "CONNECT 目标端口无效")
				return errors.New("CONNECT 目标端口无效")
			}
			target = net.JoinHostPort(host, portText)
			dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			remote, dialTrace, dialErr := p.Dial(dialCtx, host, port)
			trace = dialTrace
			if dialErr != nil {
				writeHTTPError(conn, http.StatusBadGateway, dialErr.Error())
				return dialErr
			}
			defer remote.Close()
			if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\nProxy-Agent: hypomux-split\r\n\r\n"); err != nil {
				return err
			}
			_ = conn.SetDeadline(time.Time{})
			up, down = relay(conn, reader, remote)
			return nil
		}
		return p.forwardPlainHTTP(ctx, conn, reader, request, started, &trace, &target, &up, &down)
	}()
	_ = conn.Close()
	p.finishConnection("http", target, trace, started, up, down, err)
}

// forwardPlainHTTP relays an absolute-form HTTP request to its origin server.
// It returns the transport error, if any, so the caller records the log entry.
func (p *Proxy) forwardPlainHTTP(ctx context.Context, conn net.Conn, reader *bufio.Reader, request *http.Request, started time.Time, trace *Trace, target *string, up, down *int64) error {
	if request.URL == nil || request.URL.Host == "" {
		writeHTTPError(conn, http.StatusBadRequest, "请使用绝对 URL 或 CONNECT")
		return errors.New("HTTP 代理请求缺少目标主机")
	}
	host := request.URL.Hostname()
	portText := request.URL.Port()
	if portText == "" {
		if strings.EqualFold(request.URL.Scheme, "https") {
			portText = "443"
		} else {
			portText = "80"
		}
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		writeHTTPError(conn, http.StatusBadRequest, "目标端口无效")
		return errors.New("目标端口无效")
	}
	*target = net.JoinHostPort(host, portText)
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	remote, dialTrace, dialErr := p.Dial(dialCtx, host, port)
	*trace = dialTrace
	if dialErr != nil {
		writeHTTPError(conn, http.StatusBadGateway, dialErr.Error())
		return dialErr
	}
	defer remote.Close()

	request.RequestURI = ""
	request.Header.Del("Proxy-Connection")
	request.Header.Del("Proxy-Authorization")
	request.Header.Del("Proxy-Authenticate")
	if err := request.Write(remote); err != nil {
		return fmt.Errorf("转发 HTTP 请求失败：%w", err)
	}
	_ = conn.SetDeadline(time.Time{})
	*up, *down = relay(conn, reader, remote)
	return nil
}

func writeHTTPError(writer io.Writer, status int, message string) {
	body := message + "\n"
	_, _ = fmt.Fprintf(writer,
		"HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
}
