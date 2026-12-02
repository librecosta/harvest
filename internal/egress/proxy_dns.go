package egress

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type dnsAnswer struct {
	addresses []netip.Addr
	expires   time.Time
}

type proxyResolver struct {
	endpoint *url.URL
	mu       sync.Mutex
	cache    map[string]dnsAnswer
}

func newProxyResolver(endpoint *url.URL) *proxyResolver {
	return &proxyResolver{endpoint: endpoint, cache: make(map[string]dnsAnswer)}
}

func (r *proxyResolver) lookup(ctx context.Context, _, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	cached := r.cache[host]
	r.mu.Unlock()
	if time.Now().Before(cached.expires) {
		return cached.addresses, nil
	}
	name, err := dnsmessage.NewName(host)
	if err != nil {
		return nil, ErrPolicy
	}
	deadline, bounded := ctx.Deadline()
	lookupBudget := 10 * time.Second
	if bounded {
		// Leave part of the same request budget for connecting to the vetted
		// answers and obtaining a response from the destination.
		lookupBudget = time.Until(deadline) / 2
	}
	ctx, cancel := context.WithTimeout(ctx, lookupBudget)
	defer cancel()
	type answer struct {
		addresses []netip.Addr
		ttl       uint32
		err       error
	}
	out := make(chan answer, 2)
	for _, record := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		go func() {
			addresses, ttl, err := r.query(ctx, dnsmessage.Question{Name: name, Type: record, Class: dnsmessage.ClassINET})
			out <- answer{addresses, ttl, err}
		}()
	}
	var addresses []netip.Addr
	var failure error
	ttl := uint32(60)
	for range 2 {
		result := <-out
		if errors.Is(result.err, ErrPolicy) {
			return nil, result.err
		}
		if result.err != nil {
			failure = result.err
		}
		if len(result.addresses) != 0 {
			addresses = append(addresses, result.addresses...)
			ttl = min(ttl, result.ttl)
		}
	}
	if len(addresses) == 0 {
		return nil, errors.Join(errResolve, failure)
	}
	for _, ip := range addresses {
		if !allowedIP(ip, false) {
			return nil, ErrPolicy
		}
	}
	if ttl != 0 {
		r.mu.Lock()
		if len(r.cache) >= 128 {
			clear(r.cache)
		}
		r.cache[host] = dnsAnswer{addresses, time.Now().Add(time.Duration(ttl) * time.Second)}
		r.mu.Unlock()
	}
	return addresses, nil
}

func (r *proxyResolver) query(ctx context.Context, question dnsmessage.Question) ([]netip.Addr, uint32, error) {
	query := dnsmessage.Message{Header: dnsmessage.Header{RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
	data, err := query.Pack()
	if err != nil {
		return nil, 0, err
	}
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: responseHeaderLimit,
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return proxyConnect(ctx, dialer, r.endpoint, "8.8.8.8:443", nil)
		},
	}
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://dns.google/dns-query?dns="+base64.RawURLEncoding.EncodeToString(data), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/dns-message")
	res, err := transport.RoundTrip(req)
	if err != nil {
		var verification *tls.CertificateVerificationError
		if errors.As(err, &verification) {
			return nil, 0, ErrPolicy
		}
		return nil, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusTooManyRequests {
		return nil, 0, ErrPolicy
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != http.StatusOK || media != "application/dns-message" {
		return nil, 0, errResolve
	}
	const limit = 8 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	var response dnsmessage.Message
	if err != nil || len(raw) > limit || response.Unpack(raw) != nil || !response.Response || response.Truncated ||
		response.ID != query.ID || response.RCode != dnsmessage.RCodeSuccess || len(response.Questions) != 1 || response.Questions[0] != question {
		return nil, 0, errResolve
	}
	var addresses []netip.Addr
	ttl := uint32(60)
	for _, record := range response.Answers {
		ttl = min(ttl, record.Header.TTL)
		if record.Header.Class != dnsmessage.ClassINET || record.Header.Type != question.Type {
			continue
		}
		switch value := record.Body.(type) {
		case *dnsmessage.AResource:
			addresses = append(addresses, netip.AddrFrom4(value.A))
		case *dnsmessage.AAAAResource:
			addresses = append(addresses, netip.AddrFrom16(value.AAAA))
		}
	}
	return addresses, ttl, nil
}
