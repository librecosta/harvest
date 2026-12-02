package egress

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

var (
	errConnect      = errors.New("network_connect_failed")
	errResolve      = errors.Join(ErrUnavailable, errors.New("network_dns_failed"))
	errProxyRefused = errors.Join(ErrPolicy, errors.New("proxy_handshake_refused"))
)

type lookupIP func(context.Context, string, string) ([]netip.Addr, error)

type dialLifetimeKey struct{}

func checkedAddresses(ctx context.Context, lookup lookupIP, address string, fixture bool) ([]string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrPolicy
	}
	var addresses []netip.Addr
	if ip, literalErr := netip.ParseAddr(host); literalErr == nil {
		addresses = []netip.Addr{ip}
	} else {
		host += "." // Avoid search-suffix DNS resolution.
		addresses, err = lookup(ctx, "ip", host)
	}
	if err != nil || len(addresses) == 0 {
		if errors.Is(err, ErrPolicy) {
			return nil, err
		}
		return nil, errors.Join(errResolve, ctx.Err())
	}
	// Reject mixed public/private answers and hand only a numeric destination
	// to the dialer or proxy. Neither can re-resolve the checked source name.
	for _, ip := range addresses {
		if !allowedIP(ip, fixture) {
			return nil, ErrPolicy
		}
	}
	var primary, alternate []string
	seen := make(map[netip.Addr]bool)
	prefer4 := addresses[0].Unmap().Is4()
	for _, address := range addresses {
		ip := address.Unmap()
		if seen[ip] {
			continue
		}
		seen[ip] = true
		value := net.JoinHostPort(ip.String(), port)
		if ip.Is4() == prefer4 {
			primary = append(primary, value)
		} else {
			alternate = append(alternate, value)
		}
	}
	out := make([]string, 0, min(6, len(seen)))
	for i := 0; len(out) < cap(out); i++ {
		if i < len(primary) {
			out = append(out, primary[i])
		}
		if i < len(alternate) && len(out) < cap(out) {
			out = append(out, alternate[i])
		}
	}
	return out, nil
}

// FixtureNetwork is injected by the test registry, never from YAML. Address
// validation still runs before its dial function or any proxy tunnel.
type FixtureNetwork struct {
	Lookup     func(context.Context, string, string) ([]netip.Addr, error)
	DialDirect func(context.Context, string, string) (net.Conn, error)
	RootCAs    *x509.CertPool
}

func connect(ctx context.Context, destination string, endpoint *url.URL, fixture bool, options *FixtureNetwork, routedLookup lookupIP) (net.Conn, error) {
	dialer := &net.Dialer{KeepAlive: 20 * time.Second}
	lookup, dialDirect := net.DefaultResolver.LookupNetIP, dialer.DialContext
	if routedLookup != nil {
		lookup = routedLookup
	}
	var roots *x509.CertPool
	if options != nil {
		roots = options.RootCAs
		if options.Lookup != nil {
			lookup = options.Lookup
		}
		if options.DialDirect != nil {
			dialDirect = options.DialDirect
		}
	}
	addresses, err := checkedAddresses(ctx, lookup, destination, fixture)
	if err != nil {
		return nil, err
	}
	return dialAddresses(ctx, addresses, func(attempt context.Context, address string) (net.Conn, error) {
		if endpoint != nil {
			return proxyConnect(attempt, dialer, endpoint, address, roots)
		}
		conn, err := dialDirect(attempt, "tcp", address)
		if err != nil {
			return nil, errors.Join(errConnect, attempt.Err())
		}
		return conn, nil
	})
}

func dialAddresses(ctx context.Context, addresses []string, dial func(context.Context, string) (net.Conn, error)) (net.Conn, error) {
	last := errConnect
	for i, address := range addresses {
		if ctx.Err() != nil {
			return nil, errors.Join(last, ctx.Err())
		}
		attempt, cancel := ctx, func() {}
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline && i < len(addresses)-1 {
			budget := time.Until(deadline) / time.Duration(min(3, len(addresses)-i))
			attempt, cancel = context.WithTimeout(ctx, budget)
		}
		conn, err := dial(attempt, address)
		cancel()
		if err == nil {
			return conn, nil
		}
		last = err
		if errors.Is(err, ErrPolicy) {
			return nil, err
		}
	}
	return nil, last
}

func proxyConnect(ctx context.Context, dialer *net.Dialer, endpoint *url.URL, address string, roots *x509.CertPool) (net.Conn, error) {
	if endpoint.Scheme == "socks5" {
		var auth *proxy.Auth
		if endpoint.User != nil {
			password, _ := endpoint.User.Password()
			auth = &proxy.Auth{User: endpoint.User.Username(), Password: password}
		}
		dial, err := proxy.SOCKS5("tcp", endpoint.Host, auth, dialer)
		if err != nil {
			return nil, ErrPolicy
		}
		conn, err := dial.(proxy.ContextDialer).DialContext(ctx, "tcp", address)
		if err != nil {
			// SOCKS replies can deny access. Rotate only a failed proxy TCP
			// dial or an incomplete handshake, never a reported policy reply.
			var op *net.OpError
			if errors.As(err, &op) && (isDialError(op) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || op.Timeout()) {
				return nil, errors.Join(ErrProxy, errConnect)
			}
			return nil, errors.Join(ErrProxy, errProxyRefused)
		}
		return conn, nil
	}
	conn, err := connectTunnel(ctx, dialer, endpoint, address, roots)
	if err != nil {
		return nil, errors.Join(ErrProxy, err)
	}
	return conn, nil
}

func isDialError(err error) bool {
	for err != nil {
		if op, ok := err.(*net.OpError); ok && op.Op == "dial" {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

func dialProxy(ctx context.Context, dialer *net.Dialer, endpoint *url.URL, roots *x509.CertPool) (net.Conn, error) {
	if endpoint.Scheme == "https" {
		d := tls.Dialer{NetDialer: dialer, Config: &tls.Config{
			ServerName: endpoint.Hostname(), MinVersion: tls.VersionTLS12, RootCAs: roots,
		}}
		return d.DialContext(ctx, "tcp", endpoint.Host)
	}
	return dialer.DialContext(ctx, "tcp", endpoint.Host)
}

type bufferedConn struct {
	net.Conn
	reader io.Reader
}

func (c bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func connectTunnel(ctx context.Context, dialer *net.Dialer, endpoint *url.URL, address string, roots *x509.CertPool) (net.Conn, error) {
	conn, err := dialProxy(ctx, dialer, endpoint, roots)
	if err != nil {
		var certificate *tls.CertificateVerificationError
		if errors.As(err, &certificate) {
			return nil, errProxyRefused
		}
		return nil, errConnect
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return nil, errConnect
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Host: address}, Host: address, Header: make(http.Header)}
	if endpoint.User != nil {
		password, _ := endpoint.User.Password()
		req.SetBasicAuth(endpoint.User.Username(), password)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
	}
	if req.Write(conn) != nil {
		return nil, errConnect
	}
	reader := bufio.NewReader(io.LimitReader(conn, 16<<10))
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, errConnect
	}
	if res.StatusCode != http.StatusOK {
		switch res.StatusCode {
		case 502, 503, 504:
			return nil, errConnect
		default:
			return nil, errProxyRefused
		}
	}
	buffer, err := reader.Peek(reader.Buffered())
	if err != nil || !stop() || conn.SetDeadline(time.Time{}) != nil {
		return nil, errConnect
	}
	ok = true
	if len(buffer) == 0 {
		return conn, nil
	}
	return bufferedConn{conn, io.MultiReader(bytes.NewReader(buffer), conn)}, nil
}

const responseHeaderLimit = 16 << 10

func routeTransport(endpoint *url.URL, fixture, contextTimeout bool, network *FixtureNetwork, lookup lookupIP) *http.Transport {
	var roots *x509.CertPool
	if network != nil {
		roots = network.RootCAs
	}
	// HTTP/1 permits a single accounted request without implicit HTTP/2
	// stream replay. The guarded transport also disables HTTP/1 replay.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{
		Protocols: protocols,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			if lifetime, ok := ctx.Value(dialLifetimeKey{}).(context.Context); contextTimeout && ok {
				// http.Transport detaches dials from cancellation. A V2
				// request must still stop on the Work's deadline or revocation.
				return connect(lifetime, address, endpoint, fixture, network, lookup)
			}
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			return connect(ctx, address, endpoint, fixture, network, lookup)
		},
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		MaxIdleConns:    4, MaxIdleConnsPerHost: 2, MaxConnsPerHost: 16,
		IdleConnTimeout: 30 * time.Second, TLSHandshakeTimeout: 2 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second, MaxResponseHeaderBytes: responseHeaderLimit,
		DisableCompression: true,
	}
	if contextTimeout {
		transport.TLSHandshakeTimeout = 0
		transport.ResponseHeaderTimeout = 0
	}
	return transport
}

func allowedHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "upgrade", "proxy-authorization", "proxy-connection", "transfer-encoding",
		"te", "trailer", "expect", "content-length", "host", "accept-encoding":
		return false
	}
	return true
}
