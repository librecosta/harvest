package egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestHarvestRobotsPolicy(t *testing.T) {

	value, err := parseRobots([]byte(`# Ignore this comment.
User-agent: *
Disallow: /
User-agent: Harvest
Disallow: /lower-priority
USER-AGENT: hArVeStBoT
Disallow: /private # Comments do not enter the path.
Allow: /private/open
Disallow: /private/open$
User-agent: Other
Disallow: /
User-agent: HarvestBot
Disallow: /icons/*/old$
Disallow: /%7Euser
Disallow: /encoded%2Fslash
Disallow: /café
`))
	if err != nil || value.Match != "harvestbot" {
		t.Fatalf("policy = %+v, %v", value, err)
	}
	for path, want := range map[string]bool{
		"/": true, "/lower-priority": true, "/private/closed": false, "/private/open": true,
		"/private/open/child": true, "/icons/app/old": false, "/icons/app/older": true,
		"/~user": false, "/encoded%2fslash": false, "/encoded/slash": true, "/caf%C3%A9": false,
	} {
		got, err := value.allows(path)
		if err != nil || got != want {
			t.Errorf("%s: got %t, %v, want %t", path, got, err, want)
		}
	}
	for _, raw := range []string{"<html>error</html>", "User-agent: *\nDisallow: /broken%xx", "User-agent: *\n" + strings.Repeat("Disallow: /x\n", 257)} {
		if _, err := parseRobots([]byte(raw)); err == nil {
			t.Errorf("accepted invalid or incomplete robots file")
		}
	}
	if _, err := parseRobots([]byte("# comment only\n")); err != nil {
		t.Fatal(err)
	}
}
func TestWebAdmissionRespectsRobotsOnTheAssignedOrigin(t *testing.T) {
	const origin = "http://site.example.org"
	requests := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.Header().Set("Content-Type", "text/plain")
		if r.URL.Path == RobotsPath {
			_, _ = io.WriteString(w, "User-agent: HarvestBot\nDisallow: /\n")
			return
		}
		_, _ = io.WriteString(w, "unexpected page")
	}))
	defer upstream.Close()
	pool := NewPool(Config{Profiles: []ProfileConfig{{Name: "direct", Mode: Direct, DirectRegion: "cn"}}})
	defer pool.Close()
	meter := new(testGate)
	session := pool.Session(t.Context(), Plan{Profile: "direct", Mode: Direct, Paths: pool.Advertise(1)}, Source{
		WebMethod: http.MethodGet, AllowDirect: true, RespectRobots: true, CanonicalWebRedirect: true,
		MaxRequests: 4, MaxBodyBytes: 1024, ContentTypes: []string{"text/plain"}, FixtureNetwork: &FixtureNetwork{
			Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("93.184.215.14")}, nil
			},
			DialDirect: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			},
		},
	}, "web.http", time.Second, meter.admit, WebDestination{Origin: origin})
	defer session.Close()
	makeRequest := func(raw string) error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := session.Client().Do(req)
		if res != nil {
			res.Body.Close()
		}
		return err
	}
	if err := makeRequest("http://unassigned.example.org/"); !errors.Is(err, ErrPolicy) || meter.acquired.Load() != 0 {
		t.Fatalf("an unassigned origin used the network: %v", err)
	}
	for range 2 {
		if err := makeRequest(origin + "/"); !errors.Is(err, ErrRobotsBlocked) {
			t.Fatalf("Robots was ignored: %v", err)
		}
	}
	if meter.acquired.Load() != 1 || meter.finished.Load() != 1 || len(requests) != 1 || <-requests != RobotsPath {
		t.Fatal("disallowed pages must not use quota or leave the Worker")
	}
}
