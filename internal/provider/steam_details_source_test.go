package provider

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

type evidenceSource struct {
	body  []byte
	calls int
}

func (s *evidenceSource) Do(r *http.Request) (*http.Response, error) {
	s.calls++
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(s.body)), ContentLength: int64(len(s.body)), Request: r}, nil
}

func detailsTask() SourceRequest {
	return SourceRequest{ExternalKey: "440", Kind: "steam.details",
		Params: []byte(`{"language":"english","store_country":"US"}`),
		Scope:  Scope{Locale: "en", Region: "us", EgressRegion: "cn"}}
}

func TestSteamDetailsIdentityAndBodyLimit(t *testing.T) {
	const exact = "{\n  \"alternate\" : {\"success\":true,\"data\":{\"name\":\"Fixture\", \"steam_appid\":440,\"detailed_description\":\"<b>Original</b>\"}}\n}\n"
	cases := []struct {
		name, body string
		valid      bool
	}{
		{"alternate", exact, true},
		{"direct", strings.Replace(exact, "alternate", "440", 1), true},
		{"wrong identity", strings.Replace(exact, "440", "441", 1), false},
		{"unsuccessful", strings.Replace(exact, "true", "false", 1), false},
		{"incomplete identity", strings.Replace(exact, `"steam_appid":440,`, "", 1), false},
		{"incomplete name", strings.Replace(exact, "Fixture", "", 1), false},
		{"malformed", exact[:len(exact)-3], false},
		{"duplicate", `{"440":{"success":false},"440":{"success":true,"data":{"steam_appid":440,"name":"x"}}}`, false},
		{"ambiguous", `{"a":{"success":true,"data":{"steam_appid":440,"name":"x"}},"b":{"success":true,"data":{"steam_appid":440,"name":"y"}}}`, false},
		{"conflicting direct key", `{"440":{"success":true,"data":{"steam_appid":441,"name":"x"}},"a":{"success":true,"data":{"steam_appid":440,"name":"y"}}}`, false},
		{"boundary", exact + strings.Repeat(" ", steamStorefrontBodyBytes-len(exact)), true},
		{"oversized", exact + strings.Repeat(" ", steamStorefrontBodyBytes-len(exact)+1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source := &evidenceSource{body: []byte(tc.body)}
			result := acquireSteamDetails(t.Context(), detailsTask(), source)
			details := result.Sections[0]
			if source.calls != 1 || (details.State == "present") != tc.valid {
				t.Fatalf("calls=%d result=%s/%s details=%s", source.calls, result.State, result.Code, details.State)
			}
		})
	}
}
