package ward

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	maxProxyHeaderBytes = 8 << 10
	maxClientHelloBytes = 64 << 10
	maxProxyConnections = 32
	registryPort        = "443"
	registryDialStagger = 250 * time.Millisecond
)

type dialContextFunc func(context.Context, string, string) (net.Conn, error)

type lookupIPFunc func(ctx context.Context, host string) ([]netip.Addr, error)

type registryRoutes struct {
	authorities []string
	lookup      lookupIPFunc
}

var errClientHelloCaptured = errors.New("TLS ClientHello captured")

type connectProxy struct {
	listener  net.Listener
	url       string
	allowed   map[string]bool
	clientNet *net.IPNet
	dial      dialContextFunc
	lookup    lookupIPFunc
	timeout   time.Duration
	now       func() time.Time

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	sem    chan struct{}
	wg     sync.WaitGroup

	mu               sync.Mutex
	err              error
	active           map[net.Conn]struct{}
	lastProviderByte time.Time
}

func startConnectProxy(parent context.Context, gateway, subnet string, allowed []string, timeout time.Duration, dial dialContextFunc, now func() time.Time) (*connectProxy, error) {
	return startRegistryConnectProxy(parent, gateway, subnet, allowed, registryRoutes{}, timeout, dial, now, nil)
}

func startRegistryConnectProxy(parent context.Context, gateway, subnet string, providers []string, registry registryRoutes, timeout time.Duration, dial dialContextFunc, now func() time.Time, listen func() (net.Listener, error)) (*connectProxy, error) {
	ip := net.ParseIP(gateway)
	if ip == nil || ip.To4() == nil {
		return nil, errors.New("egress network reported an invalid IPv4 gateway")
	}
	_, clientNet, err := net.ParseCIDR(subnet)
	ones, bits := 0, 0
	if err == nil {
		ones, bits = clientNet.Mask.Size()
	}
	networkIP := clientNetIP(clientNet)
	gatewayIP := ip.To4()
	if err != nil || networkIP == nil || bits != 32 || ones != 24 ||
		!clientNet.Contains(gatewayIP) ||
		gatewayIP[0] != networkIP[0] || gatewayIP[1] != networkIP[1] ||
		gatewayIP[2] != networkIP[2] || gatewayIP[3] != networkIP[3]+1 {
		return nil, errors.New("egress network reported an invalid IPv4 subnet")
	}
	if listen == nil {
		listen = func() (net.Listener, error) {
			return net.Listen("tcp4", "0.0.0.0:0") //nolint:gosec // vmnet's guest-visible gateway is not host-bindable; source admission is restricted to its attested per-run /24 below
		}
	}
	listener, err := listen()
	if err != nil {
		return nil, fmt.Errorf("listen for provider proxy: %w", err)
	}
	if dial == nil {
		d := net.Dialer{Timeout: timeout}
		dial = d.DialContext
	}
	lookup := registry.lookup
	if lookup == nil {
		lookup = rootedLookup(net.DefaultResolver)
	}
	ctx, cancel := context.WithCancel(parent)
	p := &connectProxy{
		listener: listener,
		url: "http://" + net.JoinHostPort(
			gateway,
			strconv.Itoa(listener.Addr().(*net.TCPAddr).Port),
		),
		allowed:   make(map[string]bool, len(providers)+len(registry.authorities)),
		clientNet: clientNet,
		dial:      dial,
		lookup:    lookup,
		timeout:   timeout,
		now:       now,
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
		sem:       make(chan struct{}, maxProxyConnections),
		active:    make(map[net.Conn]struct{}),
	}
	for _, authority := range registry.authorities {
		p.allowed[authority] = true
	}
	for _, authority := range providers {
		p.allowed[authority] = false
	}
	go p.serve()
	return p, nil
}

type ipResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func rootedLookup(resolver ipResolver) lookupIPFunc {
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		return resolver.LookupNetIP(ctx, "ip", host+".")
	}
}

func clientNetIP(network *net.IPNet) net.IP {
	if network == nil {
		return nil
	}
	return network.IP.To4()
}

func (p *connectProxy) URL() string {
	return p.url
}

func (p *connectProxy) Allowlist() (providers, registries []string) {
	for authority, registry := range p.allowed {
		if registry {
			registries = append(registries, authority)
		} else {
			providers = append(providers, authority)
		}
	}
	slices.Sort(providers)
	slices.Sort(registries)
	return providers, registries
}

func (p *connectProxy) LastProviderByte() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastProviderByte
}

func (p *connectProxy) serve() {
	defer close(p.done)
	for {
		conn, err := p.listener.Accept()
		if err != nil {
			if p.ctx.Err() == nil {
				p.mu.Lock()
				p.err = err
				p.mu.Unlock()
			}
			return
		}
		if !p.clientAllowed(conn.RemoteAddr()) {
			_ = conn.Close()
			continue
		}
		select {
		case p.sem <- struct{}{}:
			p.mu.Lock()
			p.active[conn] = struct{}{}
			p.mu.Unlock()
			p.wg.Add(1)
			go func() {
				defer p.wg.Done()
				defer func() { <-p.sem }()
				defer func() {
					p.mu.Lock()
					delete(p.active, conn)
					p.mu.Unlock()
				}()
				p.handle(conn)
			}()
		default:
			_ = writeProxyResponse(conn, http.StatusServiceUnavailable)
			_ = conn.Close()
		}
	}
}

func (p *connectProxy) clientAllowed(address net.Addr) bool {
	remote, ok := address.(*net.TCPAddr)
	return ok && p.clientNet.Contains(remote.IP)
}

func (p *connectProxy) handle(client net.Conn) {
	defer func() { _ = client.Close() }()
	_ = client.SetReadDeadline(time.Now().Add(p.timeout))
	limited := &io.LimitedReader{R: client, N: maxProxyHeaderBytes + 1}
	reader := bufio.NewReader(limited)
	req, err := http.ReadRequest(reader)
	headerBytes := maxProxyHeaderBytes + 1 - limited.N - int64(reader.Buffered())
	if err != nil || headerBytes > maxProxyHeaderBytes ||
		req.Method != http.MethodConnect || req.RequestURI == "" ||
		req.Host != req.RequestURI || req.ContentLength > 0 || len(req.TransferEncoding) > 0 {
		_ = writeProxyResponse(client, http.StatusBadRequest)
		return
	}
	authority, err := canonicalAuthority(req.RequestURI)
	if err != nil || authority != req.RequestURI {
		_ = writeProxyResponse(client, http.StatusForbidden)
		return
	}
	registry, ok := p.allowed[authority]
	if !ok {
		_ = writeProxyResponse(client, http.StatusForbidden)
		return
	}
	dialCtx, cancel := context.WithTimeout(p.ctx, p.timeout)
	var upstream net.Conn
	if registry {
		var status int
		upstream, status = p.dialRegistry(dialCtx, authority)
		cancel()
		if upstream == nil {
			_ = writeProxyResponse(client, status)
			return
		}
	} else {
		upstream, err = p.dial(dialCtx, "tcp", authority)
		cancel()
		if err != nil {
			_ = writeProxyResponse(client, http.StatusBadGateway)
			return
		}
	}
	defer func() { _ = upstream.Close() }()
	if err := writeProxyResponse(client, http.StatusOK); err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})

	clientTunnel := io.MultiReader(reader, client)
	expectedServerName, _, _ := net.SplitHostPort(authority)
	clientTunnel, err = requireTLSServerName(p.ctx, client, clientTunnel, expectedServerName, p.timeout)
	if err != nil {
		return
	}
	copyDone := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, clientTunnel)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		copyDone <- struct{}{}
	}()
	var fromUpstream io.Reader = upstream
	if !registry {
		fromUpstream = providerBytes{r: upstream, p: p}
	}
	go func() {
		_, _ = io.Copy(client, fromUpstream)
		if tcp, ok := client.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
		copyDone <- struct{}{}
	}()
	for completed := 0; completed < 2; completed++ {
		select {
		case <-copyDone:
		case <-p.ctx.Done():
			return
		}
	}
}

func (p *connectProxy) dialRegistry(ctx context.Context, authority string) (net.Conn, int) {
	host, port, _ := net.SplitHostPort(authority)
	addrs, err := p.lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, http.StatusBadGateway
	}
	for _, addr := range addrs {
		if !publicUnicast(addr) {
			return nil, http.StatusForbidden
		}
	}
	conn := p.dialFirst(ctx, addrs, port)
	if conn == nil {
		return nil, http.StatusBadGateway
	}
	return conn, http.StatusOK
}

func (p *connectProxy) dialFirst(ctx context.Context, addrs []netip.Addr, port string) net.Conn {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	attempts := make(chan net.Conn)
	for i, addr := range addrs {
		go func() {
			select {
			case <-time.After(time.Duration(i) * registryDialStagger):
			case <-ctx.Done():
				attempts <- nil
				return
			}
			conn, err := p.dial(ctx, "tcp", net.JoinHostPort(addr.Unmap().String(), port))
			if err != nil {
				conn = nil
			}
			attempts <- conn
		}()
	}
	var first net.Conn
	for range addrs {
		switch conn := <-attempts; {
		case conn == nil:
		case first == nil:
			first = conn
			cancel()
		default:
			_ = conn.Close()
		}
	}
	return first
}

var (
	nonPublicIPv4 = parsePrefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
		"192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	)
	globalUnicastIPv6 = netip.MustParsePrefix("2000::/3")
	nonPublicIPv6     = parsePrefixes("2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20")
)

func parsePrefixes(values ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, len(values))
	for i, value := range values {
		prefixes[i] = netip.MustParsePrefix(value)
	}
	return prefixes
}

func publicUnicast(addr netip.Addr) bool {
	if addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	inAny := func(prefixes []netip.Prefix) bool {
		return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(addr) })
	}
	if addr.Is4() {
		return !inAny(nonPublicIPv4)
	}
	return globalUnicastIPv6.Contains(addr) && !inAny(nonPublicIPv6)
}

type providerBytes struct {
	r io.Reader
	p *connectProxy
}

func (b providerBytes) Read(buf []byte) (int, error) {
	n, err := b.r.Read(buf)
	if n > 0 {
		now := b.p.now()
		b.p.mu.Lock()
		b.p.lastProviderByte = now
		b.p.mu.Unlock()
	}
	return n, err
}

func requireTLSServerName(
	parent context.Context,
	client net.Conn,
	tunnel io.Reader,
	expected string,
	timeout time.Duration,
) (io.Reader, error) {
	_ = client.SetReadDeadline(time.Now().Add(timeout))
	limited := &io.LimitedReader{R: tunnel, N: maxClientHelloBytes + 1}
	capture := &clientHelloCaptureConn{
		reader: limited,
		local:  client.LocalAddr(),
		remote: client.RemoteAddr(),
	}
	var observed string
	parser := tls.Server(capture, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			observed = hello.ServerName
			return nil, errClientHelloCaptured
		},
	})
	ctx, cancel := context.WithTimeout(parent, timeout)
	err := parser.HandshakeContext(ctx)
	cancel()
	if !errors.Is(err, errClientHelloCaptured) ||
		capture.buf.Len() > maxClientHelloBytes ||
		observed != expected {
		return nil, errors.New("TLS ClientHello does not match CONNECT authority")
	}
	_ = client.SetReadDeadline(time.Time{})
	return io.MultiReader(bytes.NewReader(capture.buf.Bytes()), limited, tunnel), nil
}

type clientHelloCaptureConn struct {
	reader io.Reader
	buf    bytes.Buffer
	local  net.Addr
	remote net.Addr
}

func (c *clientHelloCaptureConn) Read(p []byte) (int, error) {
	n, err := c.reader.Read(p)
	_, _ = c.buf.Write(p[:n])
	return n, err
}

func (*clientHelloCaptureConn) Write(p []byte) (int, error) { return len(p), nil }
func (*clientHelloCaptureConn) Close() error                { return nil }
func (c *clientHelloCaptureConn) LocalAddr() net.Addr       { return c.local }
func (c *clientHelloCaptureConn) RemoteAddr() net.Addr      { return c.remote }
func (*clientHelloCaptureConn) SetDeadline(time.Time) error { return nil }
func (*clientHelloCaptureConn) SetReadDeadline(time.Time) error {
	return nil
}

func (*clientHelloCaptureConn) SetWriteDeadline(time.Time) error {
	return nil
}

func writeProxyResponse(conn net.Conn, status int) error {
	connection := "Connection: close\r\n"
	if status == http.StatusOK {
		connection = ""
	}
	_, err := fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\n%s\r\n", status, http.StatusText(status), connection)
	return err
}

func (p *connectProxy) Close() error {
	if p == nil {
		return nil
	}
	p.cancel()
	_ = p.listener.Close()
	<-p.done
	p.mu.Lock()
	active := make([]net.Conn, 0, len(p.active))
	for conn := range p.active {
		active = append(active, conn)
	}
	p.mu.Unlock()
	for _, conn := range active {
		_ = conn.Close()
	}
	p.wg.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func canonicalAuthority(value string) (string, error) {
	if strings.ContainsAny(value, "/\\@") {
		return "", errors.New("authority contains a forbidden delimiter")
	}
	host, portText, err := net.SplitHostPort(value)
	if err != nil || host == "" || portText == "" {
		return "", errors.New("authority must be host:port")
	}
	if host != strings.ToLower(host) || strings.HasSuffix(host, ".") || net.ParseIP(host) != nil {
		return "", errors.New("authority host is not a canonical DNS name")
	}
	labels := strings.Split(host, ".")
	hasNonnumericLabel := false
	for _, label := range labels {
		if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("authority host is not a canonical DNS name")
		}
		labelNumeric := true
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", errors.New("authority host is not a canonical DNS name")
			}
			if r < '0' || r > '9' {
				labelNumeric = false
			}
		}
		if !labelNumeric {
			hasNonnumericLabel = true
		}
	}
	if len(labels) < 2 || !hasNonnumericLabel {
		return "", errors.New("authority host is not a canonical DNS name")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return "", errors.New("authority port is not canonical")
	}
	return net.JoinHostPort(host, portText), nil
}

func proxyEnvironment(proxyURL string) []string {
	return []string{
		"HTTP_PROXY=" + proxyURL,
		"HTTPS_PROXY=" + proxyURL,
		"http_proxy=" + proxyURL,
		"https_proxy=" + proxyURL,
		"NO_PROXY=",
		"no_proxy=",
	}
}

func proxyAddress(proxyURL string) (string, error) {
	u, err := url.Parse(proxyURL)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Host == "" || u.Path != "" {
		return "", errors.New("invalid proxy URL")
	}
	return u.Host, nil
}

func registryAuthorities(hosts []string) []string {
	authorities := make([]string, len(hosts))
	for i, host := range hosts {
		authorities[i] = net.JoinHostPort(host, registryPort)
	}
	return authorities
}

func (b *Backend) realizedAllowlist(hs HandoffSpec, proxy *connectProxy) ([]string, error) {
	read := b.cfg.readEgressAllowlist
	if read == nil {
		read = (*connectProxy).Allowlist
	}
	providers, registries := read(proxy)
	wantProviders := slices.Clone(b.cfg.ProviderEndpoints)
	slices.Sort(wantProviders)
	var wantRegistries []string
	if hs.Agent.EgressProfile == domain.EgressProviderRegistry {
		for _, authority := range registryAuthorities(hs.RegistryHosts) {
			if !slices.Contains(wantProviders, authority) {
				wantRegistries = append(wantRegistries, authority)
			}
		}
		slices.Sort(wantRegistries)
	}
	if !slices.Equal(providers, wantProviders) || !slices.Equal(registries, wantRegistries) {
		return nil, fmt.Errorf(
			"proxy admits providers %v and registries %v, but %s requires providers %v and registries %v",
			providers, registries, hs.Agent.EgressProfile, wantProviders, wantRegistries,
		)
	}
	allowlist := slices.Concat(providers, registries)
	slices.Sort(allowlist)
	return allowlist, nil
}

func attestHostOnlyNetwork(report NetworkReport, name string, owner Label, label string) (string, error) {
	if report.Name != name {
		return "", failf(CheckAgentEgress, "%s network inspection identified the wrong network", label)
	}
	if report.Mode != NetworkHostOnly {
		return "", failf(CheckAgentEgress, "%s network is not host-only", label)
	}
	fingerprint, err := ownedFingerprint(report.CreationDate, report.Labels, report.LabelsObserved, owner)
	if err != nil {
		return "", failw(CheckAgentEgress, err, "%s network ownership is unproven: %v", label, err)
	}
	return fingerprint, nil
}

func (b *Backend) prepareProviderEgress(ctx context.Context, hs HandoffSpec, names handoffNames, st *runState) (NetworkReport, string, []string, error) {
	st.network.attempted = true
	labels := append(runLabels(hs.RunID), st.ownershipLabel)
	if err := b.rt.CreateNetwork(ctx, names.Network, slices.Clone(labels)); err != nil {
		return NetworkReport{}, "", nil, failw(CheckAgentEgress, err, "create provider network: %v", err)
	}
	st.network.owned = true
	report, err := b.rt.InspectNetwork(ctx, names.Network)
	if err != nil {
		return NetworkReport{}, "", nil, failw(CheckAgentEgress, err, "inspect provider network: %v", err)
	}
	st.network.fingerprint, err = attestHostOnlyNetwork(report, names.Network, st.ownershipLabel, "provider")
	if err != nil {
		return NetworkReport{}, "", nil, err
	}
	proxy, err := startRegistryConnectProxy(
		ctx,
		report.IPv4Gateway,
		report.IPv4Subnet,
		b.cfg.ProviderEndpoints,
		registryRoutes{
			authorities: registryAuthorities(hs.RegistryHosts),
			lookup:      b.cfg.EgressLookupIP,
		},
		b.cfg.EgressProxyTimeout,
		b.cfg.EgressDialContext,
		b.cfg.Now,
		b.cfg.listenEgressProxy,
	)
	if err != nil {
		return NetworkReport{}, "", nil, failw(CheckAgentEgress, err, "start provider proxy: %v", err)
	}
	st.proxy = proxy
	allowlist, err := b.realizedAllowlist(hs, proxy)
	if err != nil {
		return NetworkReport{}, "", nil, failw(CheckAgentEgress, err, "realized proxy allowlist: %v", err)
	}
	return report, proxy.URL(), allowlist, nil
}
