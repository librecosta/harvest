package provider

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/egress"
)

func TestExecutorLocalAdmissionAndRedirectBoundary(t *testing.T) {
	const origin = "http://fixture.example.net"
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		switch r.URL.Path {
		case "/":
			http.Redirect(w, r, "/homepage", http.StatusFound)
		case "/homepage":
			http.Redirect(w, r, "http://unrelated.example.net/blocked", http.StatusFound)
		default:
			t.Errorf("unexpected outbound request %s", r.URL)
		}
	}))
	defer server.Close()
	op, task, err := prepare(Request{Provider: "web", Kind: "web.http", Key: origin, Scope: Conditions{EgressRegion: "cn"}})
	if err != nil {
		t.Fatal(err)
	}
	source := *op.Network
	source.RespectRobots = false
	source.FixtureNetwork = &egress.FixtureNetwork{
		Lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			if host != "fixture.example.net." {
				t.Errorf("foreign host reached DNS: %q", host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
		},
		DialDirect: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != "93.184.215.14:80" {
				t.Errorf("unexpected dial address %s", address)
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	op.Network = &source
	pool := egress.NewPool(egress.Config{Profiles: []egress.ProfileConfig{{Name: "test", Mode: egress.Direct, DirectRegion: "cn"}}})
	defer pool.Close()
	executor := NewExecutor(pool)
	opts := NetworkOptions{
		Plan:           egress.Plan{Profile: "test", Mode: egress.Direct, Paths: pool.Advertise(1)},
		RequestTimeout: time.Second,
	}
	n := 0
	opts.Admit = func(_ context.Context, trip RoundTrip) (func(Usage), error) {
		n++
		if trip.Class != WebHTTP || trip.Target != origin || trip.Method != http.MethodGet || trip.PathID != egress.Direct {
			t.Errorf("incorrect admission scope %+v", trip)
		}
		if n == 2 {
			return nil, egress.ErrDeferred
		}
		return func(usage Usage) {
			if usage.Outcome != "success" || usage.HTTPStatus != http.StatusFound {
				t.Errorf("unexpected usage %+v", usage)
			}
		}, nil
	}
	res, err := executor.execute(t.Context(), op, task, opts)
	if err != nil || res.Code != "network_quota_deferred" || n != 2 || len(requests) != 1 {
		t.Fatalf("denied redirect reached wire or got lost: %+v, %v, admitted %d, requests %d", res, err, n, len(requests))
	}
	<-requests
	n = 0
	var outcomes []string
	opts.Admit = func(_ context.Context, _ RoundTrip) (func(Usage), error) {
		n++
		return func(usage Usage) { outcomes = append(outcomes, usage.Outcome) }, nil
	}
	res, err = executor.execute(t.Context(), op, task, opts)
	if err != nil || res.State != "partial" || n != 2 || len(requests) != 2 ||
		!slices.Equal(outcomes, []string{"success", "success"}) || <-requests != "/" || <-requests != "/homepage" {
		t.Fatalf("redirect handling bypassed scope: %+v, %v, admitted %d, usage %v", res, err, n, outcomes)
	}
}
