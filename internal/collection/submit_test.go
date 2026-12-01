package collection

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

type assetFixture func(*http.Request) (*http.Response, error)

func (f assetFixture) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestWebAssetPartialWorkKeepsSuccessfulSection(t *testing.T) {
	req := collectors.Request{Provider: "web", Kind: "web.assets", Key: "http://fixture.example.net"}
	result, err := collectors.Collect(t.Context(), req, assetFixture(func(r *http.Request) (*http.Response, error) {
		kind, body := "text/html", `<title>Fixture</title><link rel="icon" href="/icon.svg">`
		switch r.URL.Path {
		case "/":
		case "/icon.svg":
			kind, body = "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><path d="M0 0L16 16"/></svg>`
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/1.1", Header: http.Header{"Content-Type": {kind}},
			Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	state, reason := terminalOutcome(result)
	if state != "partial" || reason == nil || *reason != "candidate_unavailable" {
		t.Fatalf("classified successful icon and missing manifest as %s (%v)", state, reason)
	}
	effects, _, err := submission(req, result, "CN")
	if err != nil || len(effects) != 1 || effects[0].Partial || !strings.Contains(string(effects[0].Data), "/icon.svg") {
		t.Fatalf("partial Work did not retain the independently successful icon: %+v (%v)", effects, err)
	}
	state, reason = terminalOutcome(collectors.Result{State: "failed", Code: "source_missing"})
	if state != "failed" || reason == nil || *reason != "source_missing" {
		t.Fatalf("failed work was promoted to %s (%v)", state, reason)
	}
}

func TestReceiptDigestUsesSemanticSections(t *testing.T) {
	observed := parseTime(t, "2025-07-01T00:08:00Z")
	req := collectors.Request{Provider: "steam", Kind: "steam.details", Key: "440",
		Scope: collectors.Scope{Language: "english", Market: "US"}}
	a := collectors.Section{Kind: "details", State: "present", Data: jsontext.Value(`{"name":"test"}`),
		SemanticHash: "provider-details", ObservedAt: observed}
	b := collectors.Section{Kind: "price", State: "unavailable", Evidence: "price_unavailable",
		Data: jsontext.Value(`{"currency":"USD","value":0}`), ObservedAt: observed}
	result := collectors.Result{State: "partial", Code: "price_unavailable", Sections: []collectors.Section{a, b}}
	effects, first, err := submission(req, result, "HK")
	if err != nil || first == [32]byte{} || len(effects) != 1 || effects[0].Partial {
		t.Fatalf("complete sections should survive an incomplete sibling: %+v, %v", effects, err)
	}
	b.Data = jsontext.Value(` { "value": 0, "currency": "USD" } `)
	result.Sections = []collectors.Section{b, a}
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
	req := collectors.Request{Provider: "steam", Kind: "steam.players", Key: "440",
		Scope: collectors.Scope{EgressRegion: "HK"}}
	result := collectors.Result{State: "succeeded", Sections: []collectors.Section{{Kind: "players", State: "present",
		Data: jsontext.Value(`{"player_count":0}`), SemanticHash: "true-zero", ObservedAt: claim.Add(time.Second)}}}
	row := v2queries.LockWorkReceiptFenceRow{Kind: req.Kind, WindowStart: start, WindowEnd: windowEnd, StartedAt: &claim, LeaseUntil: &expires}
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
		section := collectors.Section{Kind: tt.kind, State: "present", Data: jsontext.Value(tt.data)}
		if partial, err := partialSection("steam", section); err != nil || partial != tt.want {
			t.Errorf("partial decision for %s %s: got %v, want %v; %v", tt.kind, tt.data, partial, tt.want, err)
		}
	}
}
