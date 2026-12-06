package buildproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const Network = "default"

const natMode = "nat"

type BuildNetwork struct {
	Name        string
	Mode        string
	IPv4Gateway string
	IPv4Subnet  string
}

const (
	dialTimeout         = 30 * time.Second
	readHeaderTimeout   = 10 * time.Second
	maxHeaderBytes      = 64 << 10
	minClientPrefixBits = 16
)

var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

type dialControl func(network, address string, conn syscall.RawConn) error

type Proxy struct {
	server    *http.Server
	transport *http.Transport
	url       string
	dialer    *net.Dialer
	cancel    context.CancelFunc
	ctx       context.Context
	done      chan struct{}

	mu  sync.Mutex
	err error
}

func Start(network BuildNetwork) (*Proxy, error) {
	if network.Name != Network || network.Mode != natMode {
		return nil, fmt.Errorf("build network inspection returned network %q in mode %q, want %q in mode %q",
			network.Name, network.Mode, Network, natMode)
	}
	gateway, subnet := network.IPv4Gateway, network.IPv4Subnet
	gatewayAddr, err := netip.ParseAddr(gateway)
	if err != nil || !gatewayAddr.Is4() {
		return nil, fmt.Errorf("build network reported an invalid IPv4 gateway %q", gateway)
	}
	clients, err := netip.ParsePrefix(subnet)
	if err != nil || clients.Bits() < minClientPrefixBits || !clients.Masked().Addr().IsPrivate() ||
		!clients.Contains(gatewayAddr) {
		return nil, fmt.Errorf("build network reported an invalid IPv4 subnet %q for gateway %q", subnet, gateway)
	}
	return serve(gatewayAddr, clients, forwardableDestinationOnly)
}

func serve(gatewayAddr netip.Addr, clients netip.Prefix, control dialControl) (*Proxy, error) {
	listener, err := net.Listen("tcp4", "0.0.0.0:0") //nolint:gosec // source admission is restricted to the build network's subnet in admittedListener
	if err != nil {
		return nil, fmt.Errorf("listen for build proxy: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Proxy{
		url: "http://" + net.JoinHostPort(
			gatewayAddr.String(), strconv.Itoa(listener.Addr().(*net.TCPAddr).Port),
		),
		dialer: &net.Dialer{Timeout: dialTimeout, Control: control},
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	p.transport = &http.Transport{
		Proxy:       nil,
		DialContext: p.dial,
	}
	forward := &httputil.ReverseProxy{
		Rewrite:   func(*httputil.ProxyRequest) {},
		Transport: p.transport,
		ErrorLog:  log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	p.server = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodConnect:
				p.connect(w, r)
			case r.URL.IsAbs() && r.URL.Scheme == "http":
				forward.ServeHTTP(w, r)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}),
		ReadHeaderTimeout: readHeaderTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		defer close(p.done)
		err := p.server.Serve(admittedListener{Listener: listener, gateway: gatewayAddr, clients: clients})
		if !errors.Is(err, http.ErrServerClosed) {
			p.mu.Lock()
			p.err = err
			p.mu.Unlock()
		}
	}()
	return p, nil
}

func (p *Proxy) URL() string { return p.url }

func (p *Proxy) Close() error {
	p.cancel()
	closeErr := p.server.Close()
	<-p.done
	p.transport.CloseIdleConnections()
	p.mu.Lock()
	defer p.mu.Unlock()
	return errors.Join(p.err, closeErr)
}

func (p *Proxy) dial(ctx context.Context, _, address string) (net.Conn, error) {
	return p.dialer.DialContext(ctx, "tcp4", address)
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer func() { _ = client.Close() }()
	stop := context.AfterFunc(p.ctx, func() {
		_ = client.Close()
		_ = upstream.Close()
	})
	defer stop()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	copyDone := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, buffered)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		copyDone <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		if tcp, ok := client.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		copyDone <- struct{}{}
	}()
	<-copyDone
	<-copyDone
}

type admittedListener struct {
	net.Listener
	gateway netip.Addr
	clients netip.Prefix
}

func (l admittedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.admits(conn) {
			return conn, nil
		}
		_ = conn.Close()
	}
}

func (l admittedListener) admits(conn net.Conn) bool {
	local, localOK := conn.LocalAddr().(*net.TCPAddr)
	remote, remoteOK := conn.RemoteAddr().(*net.TCPAddr)
	if !localOK || !remoteOK {
		return false
	}
	localAddr, localOK := netip.AddrFromSlice(local.IP)
	remoteAddr, remoteOK := netip.AddrFromSlice(remote.IP)
	return localOK && remoteOK && localAddr.Unmap() == l.gateway && l.clients.Contains(remoteAddr.Unmap())
}

func forwardableDestinationOnly(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil || !forwardable(addrPort.Addr()) {
		return fmt.Errorf("build proxy refuses the destination %q", address)
	}
	return nil
}

func forwardable(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !carrierGradeNAT.Contains(addr)
}
