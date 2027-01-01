package split

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// socks5UpstreamHandshake performs a SOCKS5 client handshake on conn and asks
// the upstream server to connect to host:port. Domain names are sent as-is so
// the upstream resolves them remotely, keeping DNS off the local network.
func socks5UpstreamHandshake(conn net.Conn, host string, port int, user, pass string) error {
	methods := []byte{0x00}
	if user != "" || pass != "" {
		methods = []byte{0x00, 0x02}
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return fmt.Errorf("上游 SOCKS5 握手发送失败：%w", err)
	}
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn, header); err != nil {
		return fmt.Errorf("上游 SOCKS5 握手读取失败：%w", err)
	}
	if header[0] != 0x05 {
		return errors.New("上游代理不是 SOCKS5 服务")
	}
	switch header[1] {
	case 0x00:
	case 0x02:
		if user == "" && pass == "" {
			return errors.New("上游 SOCKS5 要求用户名密码认证")
		}
		if len(user) > 255 || len(pass) > 255 {
			return errors.New("上游 SOCKS5 用户名或密码过长")
		}
		auth := []byte{0x01, byte(len(user))}
		auth = append(auth, user...)
		auth = append(auth, byte(len(pass)))
		auth = append(auth, pass...)
		if _, err := conn.Write(auth); err != nil {
			return fmt.Errorf("上游 SOCKS5 认证发送失败：%w", err)
		}
		if _, err := io.ReadFull(conn, header); err != nil {
			return fmt.Errorf("上游 SOCKS5 认证读取失败：%w", err)
		}
		if header[1] != 0x00 {
			return errors.New("上游 SOCKS5 用户名或密码错误")
		}
	case 0xFF:
		return errors.New("上游 SOCKS5 拒绝了所有认证方式")
	default:
		return fmt.Errorf("上游 SOCKS5 选择了不支持的认证方式 0x%02x", header[1])
	}

	request := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			request = append(request, 0x01)
			request = append(request, v4...)
		} else {
			request = append(request, 0x04)
			request = append(request, ip.To16()...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return errors.New("目标主机名长度无效")
		}
		request = append(request, 0x03, byte(len(host)))
		request = append(request, host...)
	}
	request = append(request, byte(port>>8), byte(port&0xff))
	if _, err := conn.Write(request); err != nil {
		return fmt.Errorf("上游 SOCKS5 请求发送失败：%w", err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return fmt.Errorf("上游 SOCKS5 应答读取失败：%w", err)
	}
	if reply[0] != 0x05 {
		return errors.New("上游 SOCKS5 应答格式错误")
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("上游 SOCKS5 连接目标失败（应答码 0x%02x）", reply[1])
	}
	if err := discardSOCKSAddress(conn, reply[3]); err != nil {
		return err
	}
	return nil
}

func discardSOCKSAddress(conn io.Reader, addressType byte) error {
	var length int
	switch addressType {
	case 0x01:
		length = 4
	case 0x04:
		length = 16
	case 0x03:
		buffer := make([]byte, 1)
		if _, err := io.ReadFull(conn, buffer); err != nil {
			return err
		}
		length = int(buffer[0])
	default:
		return fmt.Errorf("上游 SOCKS5 返回了未知地址类型 0x%02x", addressType)
	}
	buffer := make([]byte, length+2)
	_, err := io.ReadFull(conn, buffer)
	return err
}

// httpUpstreamHandshake issues an HTTP CONNECT request to the upstream proxy.
func httpUpstreamHandshake(conn net.Conn, host string, port int, user, pass string) error {
	target := net.JoinHostPort(host, strconv.Itoa(port))
	var builder strings.Builder
	fmt.Fprintf(&builder, "CONNECT %s HTTP/1.1\r\n", target)
	fmt.Fprintf(&builder, "Host: %s\r\n", target)
	if user != "" || pass != "" {
		credentials := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		fmt.Fprintf(&builder, "Proxy-Authorization: Basic %s\r\n", credentials)
	}
	builder.WriteString("Proxy-Connection: Keep-Alive\r\n\r\n")
	if _, err := io.WriteString(conn, builder.String()); err != nil {
		return fmt.Errorf("上游 HTTP 代理请求发送失败：%w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return fmt.Errorf("上游 HTTP 代理应答读取失败：%w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("上游 HTTP 代理拒绝 CONNECT：%s", response.Status)
	}
	return nil
}
