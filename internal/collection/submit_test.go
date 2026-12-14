package collection

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

type assetFixture func(*http.Request) (*http.Response, error)

func (f assetFixture) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebPartialWorkKeepsHTTPResponse(t *testing.T) {
	req := provider.Request{Provider: "web", Kind: "web.http", Key: "http://fixture.example.net"}
	result, err := provider.Collect(t.Context(), req, assetFixture(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/1.1", Header: http.Header{"Content-Type": {"application/json"}},
			Request: r, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	state, reason := terminalOutcome(result)
	if state != "partial" || reason == nil || *reason != "non_html" {
		t.Fatalf("response classified as %s (%v)", state, reason)
	}
	effects, _, err := submission(req, result, "CN")
	if err != nil || len(effects) != 1 || effects[0].Section != "http" {
		t.Fatalf("HTTP evidence was lost: %+v (%v)", effects, err)
	}
}

func TestReceiptDigestUsesSemanticSections(t *testing.T) {
	observed := parseTime(t, "2025-07-01T00:08:00Z")
	req := provider.Request{Provider: "steam", Kind: "steam.details", Key: "440",
		Scope: provider.Conditions{Language: "english", Market: "US"}}
	a := provider.Section{Kind: "details", State: "present", Data: jsontext.Value(`{"name":"test"}`),
		SemanticHash: "provider-details", ObservedAt: observed}
	b := provider.Section{Kind: "price", State: "unavailable", Evidence: "price_unavailable",
		Data: jsontext.Value(`{"currency":"USD","value":0}`), ObservedAt: observed}
	result := provider.Result{State: "partial", Code: "price_unavailable", Sections: []provider.Section{a, b}}
	effects, first, err := submission(req, result, "HK")
	if err != nil || first == [32]byte{} || len(effects) != 1 || effects[0].Partial {
		t.Fatalf("complete sections should survive an incomplete sibling: %+v, %v", effects, err)
	}
	b.Data = jsontext.Value(` { "value": 0, "currency": "USD" } `)
	result.Sections = []provider.Section{b, a}
	if _, replay, err := submission(req, result, "HK"); err != nil || first != replay {
		t.Fatalf("same sections in another order do not match: %v", err)
	}
	result.Sections[0].ObservedAt = observed.Add(time.Second)
	if _, changed, err := submission(req, result, "HK"); err != nil || first == changed {
		t.Fatalf("receipt did not bind the observation instant: %v", err)
	}
}

func TestPlayersZeroKeepsItsHourlyObservation(t *testing.T) {
	start := parseTime(t, "2025-07-01T00:00:00Z")
	windowEnd := start.Add(time.Hour)
	claim := start.Add(8 * time.Minute)
	expires := windowEnd.Add(30 * time.Second)
	req := provider.Request{Provider: "steam", Kind: "steam.players", Key: "440",
		Scope: provider.Conditions{EgressRegion: "HK"}}
	result := provider.Result{State: "succeeded", Sections: []provider.Section{{Kind: "players", State: "present",
		Data: jsontext.Value(`{"player_count":0}`), SemanticHash: "true-zero", ObservedAt: claim.Add(time.Second)}}}
	row := queries.LockWorkReceiptFenceRow{Kind: req.Kind, WindowStart: start, WindowEnd: windowEnd, StartedAt: &claim, LeaseUntil: &expires}
	if !validObservations(row, result) {
		t.Fatal("valid zero sample rejected")
	}
	effects, _, err := submission(req, result, "HK")
	if err != nil || len(effects) != 1 || !effects[0].Sample || effects[0].ConditionKey != "{}" || effects[0].EgressRegion != "HK" {
		t.Fatalf("invalid Players effect: %+v, %v", effects, err)
	}
	result.Sections[0].ObservedAt = windowEnd
	if validObservations(row, result) {
		t.Fatal("a sample from the next hour would fill the previous hour")
	}
}

func TestTruncatedSteamSectionProtectsCurrentResult(t *testing.T) {
	for _, tt := range []struct {
		kind, data string
		want       bool
	}{
		{"assets", `{"truncated":true}`, true},
		{"media", `{"truncated":false}`, false},
		{"rich_details", `{"truncated":["about"]}`, true},
		{"rich_details", `{"invalid":["about"]}`, true},
	} {
		section := provider.Section{Kind: tt.kind, State: "present", Data: jsontext.Value(tt.data)}
		if partial := provider.SteamSectionPartial(section); partial != tt.want {
			t.Errorf("partial decision for %s %s: got %v, want %v", tt.kind, tt.data, partial, tt.want)
		}
	}
}

func TestRetryWindowAndUpstreamAttribution(t *testing.T) {
	now := time.Now()
	feedback := RouteFeedback{RetrySeconds: 4, RetryAfter: 10}
	if got := retryWithinWork(now, now.Add(20*time.Second), 1, 2, feedback); got != 10 {
		t.Fatalf("retry ignored Retry-After: %d", got)
	}
	if retryWithinWork(now, now.Add(13*time.Second), 1, 2, feedback) != 0 ||
		retryWithinWork(now, now.Add(time.Minute), 2, 2, feedback) != 0 {
		t.Fatal("retry escaped Work time or attempt limit")
	}
	for _, code := range []string{"upstream_unavailable", "upstream_throttled", "resolver_servfail", "body_timeout", "body_interrupted"} {
		if !temporaryFailure(code, "response_body") || routeFailure(code, "response_headers") {
			t.Errorf("%s must retry without lowering route quality", code)
		}
	}
	if temporaryFailure("upstream_forbidden", "") || temporaryFailure("robots_blocked", "") ||
		!routeFailure("proxy_unavailable", "proxy_connect") {
		t.Fatal("incorrect business and proxy outcome classification")
	}
}

func TestSiteDomainWorkKeys(t *testing.T) {
	sources := []string{"https://one.example.co.uk", "https://two.example.co.uk:8443",
		"https://site.github.io", "http://1.1.1.1", "https://[2606:4700:4700::1111]"}
	dns, rdap := kindSources("web.dns", sources), kindSources("web.rdap", sources)
	if !slices.Equal(dns, []string{"one.example.co.uk", "two.example.co.uk", "site.github.io"}) ||
		!slices.Equal(rdap, []string{"example.co.uk", "github.io"}) {
		t.Fatalf("unexpected DNS or RDAP Work keys: %v %v", dns, rdap)
	}
}

func TestEmptySteamPriceCompletesWithoutChangingFacts(t *testing.T) {
	req := provider.Request{Provider: "steam", Kind: "steam.price", Key: "570840", Scope: provider.Conditions{Language: "schinese", Market: "HK", EgressSet: "INTL"}}
	result, err := provider.Collect(t.Context(), req, assetFixture(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"570840":{"success":true,"data":[]}}`)), Request: r}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	result, err = provider.Normalize(req, result)
	if err != nil {
		t.Fatal(err)
	}
	state, why := terminalOutcome(result)
	effects, _, err := submission(req, result, "US")
	if err != nil || state != "completed" || why == nil || *why != "price_unavailable" || len(effects) != 0 || requestState([]RequestWork{{State: state}}) != "completed" {
		t.Fatalf("empty quote: %s %v, %d effects: %v", state, why, len(effects), err)
	}
}

func TestRegionalSteamPriceWork(t *testing.T) {
	plan := PlanSpec{Provider: "steam", Kind: "steam.price", Schedule: ScheduleSpec{Type: FixedInterval, TimeZone: "UTC", Anchor: parseTime(t, "2026-01-01T00:00:00Z"), IntervalSeconds: 86400}}
	quotes := map[string]string{"HK": "HKD", "TW": "TWD", "JP": "JPY", "DE": "EUR", "BR": "BRL", "TR": "USD", "RU": "RUB", "AR": "USD"}
	for market := range quotes {
		plan.Scopes = append(plan.Scopes, Scope{Language: "schinese", Market: market})
	}
	plan, _, err := plan.validate()
	if err != nil || len(plan.Scopes) != 8 {
		t.Fatal(plan, err)
	}
	for _, scope := range plan.Scopes {
		req := provider.Request{Provider: "steam", Kind: plan.Kind, Key: "1735700", Scope: provider.Conditions{Language: scope.Language, Market: scope.Market, EgressSet: scope.EgressSet}}
		if provider.MaxRequests(req) != 1 || scope.EgressSet != "INTL" {
			t.Fatal(req)
		}
		count := 0
		result, err := provider.Collect(t.Context(), req, assetFixture(func(r *http.Request) (*http.Response, error) {
			count++
			if r.URL.RequestURI() != "/api/appdetails?appids=1735700&cc="+scope.Market+"&filters=price_overview&l=schinese" {
				t.Fatal(r.URL)
			}
			formatted := ""
			if quotes[scope.Market] == "USD" {
				formatted = "$13.00 USD"
			}
			body := `{"1735700":{"success":true,"data":{"price_overview":{"currency":"` + quotes[scope.Market] + `","initial":1300,"final":1300,"discount_percent":0,"final_formatted":"` + formatted + `"}}}}`
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}))
		if err != nil || count != 1 || result.State != "succeeded" {
			t.Fatalf("%v %v %v", scope, result, err)
		}
		effects, _, err := submission(req, result, "US")
		expected := `{"language":"schinese","market":"` + scope.Market + `"}`
		if err != nil || len(effects) != 1 || effects[0].Section != "price" ||
			effects[0].ConditionKey != expected || effects[0].EgressRegion != "US" {
			t.Fatal(scope, effects, err)
		}
	}
	plan.Scopes = append(plan.Scopes, plan.Scopes[0])
	if _, _, err := plan.validate(); err == nil {
		t.Fatal("duplicate market")
	}
}
