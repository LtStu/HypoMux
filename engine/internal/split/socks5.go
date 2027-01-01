package split

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

const (
	socks5Version   = 0x05
	socks5CmdStream = 0x01

	socksRepSuccess           = 0x00
	socksRepGeneralFailure    = 0x01
	socksRepNetworkUnreach    = 0x03
	socksRepHostUnreach       = 0x04
	socksRepConnectionRefused = 0x05
	socksRepCommandNotSupport = 0x07
	socksRepAddressNotSupport = 0x08
)

// HandleSOCKS serves one SOCKS5 connection (no authentication, CONNECT only).
// The handshake performs address-agnostic dialing through the egress policy in
// Proxy.Dial, so a domain request is resolved by the pinned DNS path or by the
// upstream proxy, never by the wired adapter's system resolver.
func (p *Proxy) HandleSOCKS(ctx context.Context, conn net.Conn) {
	started := time.Now()
	p.beginConnection()
	var trace Trace
	target := ""
	var up, down int64
	err := func() error {
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		reader := bufio.NewReader(conn)
		header := make([]byte, 2)
		if _, err := io.ReadFull(reader, header); err != nil {
			return fmt.Errorf("读取 SOCKS5 握手失败：%w", err)
		}
		if header[0] != socks5Version {
			return fmt.Errorf("不支持的 SOCKS 版本 0x%02x", header[0])
		}
		methods := make([]byte, int(header[1]))
		if _, err := io.ReadFull(reader, methods); err != nil {
			return fmt.Errorf("读取 SOCKS5 认证方法失败：%w", err)
		}
		// Loopback only: no-authentication is the only accepted method.
		if _, err := conn.Write([]byte{socks5Version, 0x00}); err != nil {
			return err
		}
		request := make([]byte, 4)
		if _, err := io.ReadFull(reader, request); err != nil {
			return fmt.Errorf("读取 SOCKS5 请求失败：%w", err)
		}
		if request[0] != socks5Version {
			return fmt.Errorf("SOCKS5 请求版本错误 0x%02x", request[0])
		}
		if request[1] != socks5CmdStream {
			_ = writeSOCKSReply(conn, socksRepCommandNotSupport, nil, 0)
			return fmt.Errorf("不支持的 SOCKS5 命令 0x%02x", request[1])
		}
		host, err := readSOCKSAddress(reader, request[3])
		if err != nil {
			_ = writeSOCKSReply(conn, socksRepAddressNotSupport, nil, 0)
			return err
		}
		portBytes := make([]byte, 2)
		if _, err := io.ReadFull(reader, portBytes); err != nil {
			return fmt.Errorf("读取 SOCKS5 端口失败：%w", err)
		}
		port := int(binary.BigEndian.Uint16(portBytes))
		target = net.JoinHostPort(host, strconv.Itoa(port))

		dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		remote, dialTrace, dialErr := p.Dial(dialCtx, host, port)
		trace = dialTrace
		if dialErr != nil {
			_ = writeSOCKSReply(conn, socksReplyCode(dialErr), nil, 0)
			return dialErr
		}
		defer remote.Close()
		if err := writeSOCKSReply(conn, socksRepSuccess, net.IPv4zero, 0); err != nil {
			return err
		}
		_ = conn.SetDeadline(time.Time{})
		up, down = relay(conn, reader, remote)
		return nil
	}()
	_ = conn.Close()
	p.finishConnection("socks5", target, trace, started, up, down, err)
}

func readSOCKSAddress(reader io.Reader, addressType byte) (string, error) {
	switch addressType {
	case 0x01:
		buffer := make([]byte, 4)
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", err
		}
		return net.IP(buffer).String(), nil
	case 0x04:
		buffer := make([]byte, 16)
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", err
		}
		return net.IP(buffer).String(), nil
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(reader, length); err != nil {
			return "", err
		}
		if length[0] == 0 {
			return "", errors.New("SOCKS5 域名为空")
		}
		buffer := make([]byte, int(length[0]))
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", err
		}
		return string(buffer), nil
	default:
		return "", fmt.Errorf("不支持的 SOCKS5 地址类型 0x%02x", addressType)
	}
}

func writeSOCKSReply(writer io.Writer, code byte, ip net.IP, port int) error {
	v4 := ip.To4()
	if v4 == nil {
		v4 = net.IPv4zero.To4()
	}
	reply := []byte{socks5Version, code, 0x00, 0x01, v4[0], v4[1], v4[2], v4[3], byte(port >> 8), byte(port & 0xff)}
	_, err := writer.Write(reply)
	return err
}

func socksReplyCode(err error) byte {
	switch {
	case errors.Is(err, ErrHotspotUnavailable):
		return socksRepNetworkUnreach
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return socksRepHostUnreach
	case errors.Is(err, context.Canceled):
		return socksRepGeneralFailure
	default:
		return socksRepConnectionRefused
	}
}
