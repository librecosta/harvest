package provider

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSteamPriceOnly(t *testing.T) {
	req := Request{Provider: "steam", Kind: "steam.price", Key: "730", Scope: Conditions{Language: "schinese", Market: "HK", EgressSet: "INTL"}}
	const price = `{"730":{"success":true,"data":{"price_overview":{"currency":"HKD","initial":1000,"final":800,"discount_percent":20}}}}`
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"discount", price, true},
		{"full", strings.NewReplacer("800", "1000", ":20}", ":0}").Replace(price), true},
		{"free", `{"730":{"success":true,"data":{"is_free":true}}}`, false},
		{"unreleased", `{"730":{"success":true,"data":{"release_date":{"coming_soon":true}}}}`, false},
		{"unavailable", `{"730":{"success":false}}`, false},
		{"currency", strings.Replace(price, "HKD", "USD", 1), false},
		{"wrong key", strings.Replace(price, "730", "731", 1), false},
		{"ambiguous", strings.Replace(price, "{", `{"731":{},`, 1), false},
		{"amount", strings.Replace(price, "800", "1100", 1), false},
		{"discount range", strings.Replace(price, ":20}", ":101}", 1), false},
	} {
		calls := 0
		res, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.RequestURI() != "/api/appdetails?appids=730&cc=HK&filters=price_overview&l=schinese" {
				t.Fatal(r.URL.RequestURI())
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
		}))
		if err != nil || calls != 1 || len(res.Sections) != 1 || res.Sections[0].Kind != "price" || (res.State == "succeeded") != tc.valid || (len(res.Sections[0].Data) > 0) != tc.valid {
			t.Fatalf("%s: calls=%d state=%s code=%s err=%v", tc.name, calls, res.State, res.Code, err)
		}
		if tc.valid {
			res.Sections[0].Data = []byte(strings.Replace(string(res.Sections[0].Data), "HKD", "USD", 1))
			if _, err = Normalize(req, res); err == nil {
				t.Fatal("Center accepted wrong currency")
			}
		}
	}
	req.Scope.Market = "US"
	if MaxRequests(req) != 0 {
		t.Fatal("independent US price work allowed")
	}
}
