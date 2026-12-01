package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDecodeSnapshot(t *testing.T) {
	for _, tc := range []struct {
		label, provider, body, outcome string
		keys                           []string
	}{
		{"deduplicated Steam", "steam", `{"app_ids":["2","1","1"]}`, syncOK, []string{"1", "2"}},
		{"empty Steam", "steam", `{"app_ids":[]}`, syncOK, []string{}},
		{"deduplicated Web", "web", `{"urls":["https://EXAMPLE.COM:443/","https://example.com/","http://example.org:8080/"]}`,
			syncOK, []string{"http://example.org:8080", "https://example.com"}},
		{"empty Web", "web", `{"urls":[]}`, syncOK, []string{}},
		{"omitted", "steam", `{}`, syncInvalidSnapshot, nil},
		{"null document", "steam", `null`, syncInvalidSnapshot, nil},
		{"null list", "steam", `{"app_ids":null}`, syncInvalidSnapshot, nil},
		{"null member", "steam", `{"app_ids":["1",null]}`, syncInvalidMember, nil},
		{"numeric member", "steam", `{"app_ids":[1]}`, syncInvalidSnapshot, nil},
		{"noncanonical Steam", "steam", `{"app_ids":["1","02"]}`, syncInvalidMember, nil},
		{"out-of-range Steam", "steam", `{"app_ids":["1","4294967296"]}`, syncInvalidMember, nil},
		{"duplicate field", "steam", `{"app_ids":["1"],"app_ids":[]}`, syncInvalidSnapshot, nil},
		{"case alias", "steam", `{"APP_IDS":[]}`, syncInvalidSnapshot, nil},
		{"trailing document", "steam", `{"app_ids":[]} {}`, syncInvalidSnapshot, nil},
		{"partial page", "steam", `{"app_ids":["1"],"next":"more"}`, syncInvalidSnapshot, nil},
		{"foreign Provider", "web", `{"app_ids":["1"]}`, syncInvalidSnapshot, nil},
		{"invalid Web member", "web", `{"urls":["https://example.com/","file:///test"]}`, syncInvalidMember, nil},
		{"Web subpath", "web", `{"urls":["https://example.com/","https://example.com/catalog"]}`, syncInvalidMember, nil},
		{"private Web member", "web", `{"urls":["http://127.0.0.1/"]}`, syncInvalidMember, nil},
	} {
		t.Run(tc.label, func(t *testing.T) {
			keys, outcome := decodeSnapshot(tc.provider, []byte(tc.body))
			if outcome != tc.outcome || !slices.Equal(keys, tc.keys) || (keys == nil) != (tc.keys == nil) {
				t.Fatalf("got (%v, %s), want (%v, %s)", keys, outcome, tc.keys, tc.outcome)
			}
		})
	}
}

func TestSnapshotBounds(t *testing.T) {
	for _, body := range []string{
		strings.Repeat(" ", maxSnapshotSize+1),
		`{"app_ids":[` + strings.Repeat(`"1",`, maxSnapshotMembers) + `"1"]}`,
	} {
		if keys, outcome := decodeSnapshot("steam", []byte(body)); outcome != syncSnapshotTooLarge || keys != nil {
			t.Fatalf("got (%v, %s), want an oversized snapshot rejection", keys, outcome)
		}
	}
}

func TestSnapshotHTTP(t *testing.T) {
	var redirected atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer other.Close()
	product := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-token" ||
			r.Header.Get("Accept-Encoding") != "identity" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/good":
			fmt.Fprint(w, `{"app_ids":["1"]}`)
		case "/redirect":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "/partial":
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, `{"app_ids":["1"]}`)
		case "/coded":
			w.Header().Set("Content-Encoding", "gzip")
			fmt.Fprint(w, `{"app_ids":["1"]}`)
		case "/disconnected":
			w.Header().Set("Content-Length", "100")
			fmt.Fprint(w, `{"app_ids":["1"]}`)
		case "/oversized":
			w.Header().Set("Content-Length", fmt.Sprint(maxSnapshotSize+1))
			fmt.Fprint(w, `{"app_ids":["1"]}`)
		}
	}))
	defer product.Close()
	client := newSnapshotClient()
	if client.privateHTTP.Transport.(*http.Transport).Proxy != nil || client.secureHTTP.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("product source transport must not use ambient proxies")
	}
	for _, tc := range []struct{ path, want string }{
		{"/good", syncOK}, {"/redirect", syncRequestFailed}, {"/partial", syncRequestFailed},
		{"/coded", syncInvalidSnapshot}, {"/disconnected", syncRequestFailed}, {"/oversized", syncSnapshotTooLarge},
	} {
		t.Run(tc.path, func(t *testing.T) {
			keys, outcome := client.snapshot(context.Background(), "steam", product.URL+tc.path, "fixture-token")
			if outcome != tc.want || (tc.want == syncOK && !slices.Equal(keys, []string{"1"})) || (tc.want != syncOK && keys != nil) {
				t.Fatalf("got (%v, %s), want %s", keys, outcome, tc.want)
			}
		})
	}
	if redirected.Load() {
		t.Fatal("followed an unregistered destination")
	}
}

func TestValidateEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"https://product.example.com/internal/v2/harvest/sites", "http://gofurry-api:8080/list", "http://127.0.0.1:8080/list",
		"http://[::1]:8080/list", "http://100.101.102.103/list", "https://[2001:db8::1]/list",
	} {
		if !validEndpoint(endpoint) {
			t.Errorf("valid endpoint rejected: %s", endpoint)
		}
	}
	for _, endpoint := range []string{
		"http://product.example.com/list", "http://169.254.169.254/list", "http://[fe80::1%25interface]/list", "https://0.0.0.0/list",
		"https://username:password@example.com/list", "https://example.com/list?", "https://example.com/list#value", "https://example.com:65536/list",
		"ftp://product/list", "https://-invalid.com/list", "https://product:/list", "https://product/list%2Fmore",
	} {
		if validEndpoint(endpoint) {
			t.Errorf("invalid endpoint accepted: %s", endpoint)
		}
	}
}
