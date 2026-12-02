package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
	"time"
	"uuid"
)

type deadlineTestGate struct {
	testGate
	timeout time.Duration
	usages  chan Usage
}

func (g *deadlineTestGate) Acquire(ctx context.Context, in Intent) (Grant, error) {
	grant, err := g.testGate.Acquire(ctx, in)
	grant.LocalTimeout = g.timeout
	return grant, err
}

func (g *deadlineTestGate) Finish(_ context.Context, _ uuid.UUID, usage Usage) {
	g.usages <- usage
}

func TestV2RequestDeadlineIncludesSlowDial(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	}))
	defer origin.Close()
	for _, test := range []struct {
		name        string
		timeout     time.Duration
		wantSuccess bool
	}{
		{"slow connection within policy", 4 * time.Second, true},
		{"short configured budget", 80 * time.Millisecond, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := NewPool(Config{Profiles: []ProfileConfig{{Name: "direct", Mode: Direct}}})
			defer pool.Close()
			gate := &deadlineTestGate{timeout: test.timeout, usages: make(chan Usage, 1)}
			s := pool.Session(t.Context(), Plan{Profile: "direct", Mode: Direct, Paths: pool.Advertise(1)}, Source{
				Origins: []string{origin.URL}, AllowDirect: true, MaxRequests: 1, MaxBodyBytes: 32,
				ContentTypes: []string{"text/plain"}, Fixture: true, ContextTimeout: true,
				FixtureNetwork: &FixtureNetwork{
					Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
						return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
					},
					DialDirect: func(ctx context.Context, network, address string) (net.Conn, error) {
						timer := time.NewTimer(2150 * time.Millisecond)
						defer timer.Stop()
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-timer.C:
							return (&net.Dialer{}).DialContext(ctx, network, address)
						}
					},
				},
			}, "test", "web.http", gate)
			defer s.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Client().Do(req)
			if test.wantSuccess {
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || string(body) != "ok" {
					t.Fatalf("body %q: %v", body, err)
				}
			} else if res != nil || !errors.Is(err, ErrUnavailable) {
				t.Fatalf("short deadline returned %v, %v", res, err)
			}
			if got := <-gate.usages; !test.wantSuccess && got.FailureStage != "connection" {
				t.Fatalf("short budget failed at %q", got.FailureStage)
			}
		})
	}
}

func TestV2ProxyDenialIsPolicy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	const profile = "proxy"
	pool := NewPool(Config{Profiles: []ProfileConfig{{Name: profile, Mode: RequireProxy, Endpoints: []string{"fixture"}}},
		Endpoints: []EndpointConfig{{ID: "fixture", URL: proxy.URL, Concurrency: 1, Enabled: true, BytesPerMinute: 1 << 20}}})
	defer pool.Close()
	gate := &deadlineTestGate{timeout: 4 * time.Second, usages: make(chan Usage, 1)}
	const origin = "http://source.example.org"
	session := pool.Session(t.Context(), Plan{Profile: profile, Mode: RequireProxy, Paths: pool.Advertise(1)}, Source{
		WebMethod: http.MethodGet, MaxRequests: 1, MaxBodyBytes: 1024, ContextTimeout: true,
		FixtureNetwork: &FixtureNetwork{Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		}},
	}, "test", "web.http", gate, WebDestination{ID: uuid.NewV7(), Origin: origin})
	defer session.Close()
	target, err := url.JoinPath(origin, "/")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := session.Client().Do(req); !errors.Is(err, ErrPolicy) {
		if response != nil {
			response.Body.Close()
		}
		t.Fatalf("denied CONNECT returned %v", err)
	}
	usage := <-gate.usages
	if usage.Outcome != "policy" || usage.FailureStage != "proxy_connect" {
		t.Fatalf("proxy denial usage classified as %+v", usage)
	}
}
