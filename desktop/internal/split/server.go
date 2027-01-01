package split

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
)

// Endpoints are the loopback addresses the split proxy listens on.
type Endpoints struct {
	SOCKS string `json:"socks,omitempty"`
	HTTP  string `json:"http,omitempty"`
}

// Server owns the loopback SOCKS5 and HTTP listeners.
type Server struct {
	proxy *Proxy

	mu           sync.Mutex
	socks        net.Listener
	http         net.Listener
	endpoints    Endpoints
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup
	running      bool
}

// NewServer wraps a proxy core into a listening server.
func NewServer(proxy *Proxy) *Server { return &Server{proxy: proxy} }

// Start binds the SOCKS5 and HTTP listeners on host. Both ports are required
// to be valid; callers that only need one listener can pass the same value
// policy by using StartWith, kept simple here by always starting both.
func (s *Server) Start(host string, socksPort, httpPort int) (Endpoints, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return s.endpoints, nil
	}
	if host == "" {
		host = "127.0.0.1"
	}
	socksListener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(socksPort)))
	if err != nil {
		return Endpoints{}, err
	}
	httpListener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(httpPort)))
	if err != nil {
		socksListener.Close()
		return Endpoints{}, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx, s.cancel = ctx, cancel
	s.socks, s.http = socksListener, httpListener
	s.endpoints = Endpoints{
		SOCKS: socksListener.Addr().String(),
		HTTP:  httpListener.Addr().String(),
	}
	s.running = true
	s.wg.Add(2)
	go s.acceptLoop(socksListener, s.proxy.HandleSOCKS)
	go s.acceptLoop(httpListener, s.proxy.HandleHTTP)
	return s.endpoints, nil
}

func (s *Server) acceptLoop(listener net.Listener, handle func(context.Context, net.Conn)) {
	defer s.wg.Done()
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-s.ctx.Done():
				return
			default:
			}
			continue
		}
		go handle(s.ctx, conn)
	}
}

// StartPorts binds listeners on OS-assigned ports and returns the actual
// addresses. Tests and the manager use it to avoid fixed-port conflicts.
func (s *Server) StartPorts(host string, socksPort, httpPort int) (Endpoints, error) {
	return s.Start(host, socksPort, httpPort)
}

// Stop closes the listeners. Established connections finish on their own
// when the client closes them or the process exits.
func (s *Server) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	cancel := s.cancel
	socksListener, httpListener := s.socks, s.http
	s.running = false
	s.endpoints = Endpoints{}
	s.mu.Unlock()

	cancel()
	_ = socksListener.Close()
	_ = httpListener.Close()
	s.wg.Wait()
}

// Running reports whether the listeners are active.
func (s *Server) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Endpoints returns the bound addresses, or zero values when stopped.
func (s *Server) Endpoints() Endpoints {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.endpoints
}

// Proxy exposes the proxy core for configuration updates.
func (s *Server) Proxy() *Proxy { return s.proxy }
