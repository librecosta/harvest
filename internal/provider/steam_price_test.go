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
		state      string
	}{
		{"discount", price, "priced"},
		{"zero", strings.NewReplacer(":800", ":0", ":20}", ":100}").Replace(price), "zero_price"},
		{"empty array", `{"730":{"success":true,"data":[ ]}}`, "confirmed_empty"},
		{"empty object", `{"730":{"success":true,"data":{}}}`, "confirmed_empty"},
		{"nonempty array", `{"730":{"success":true,"data":[{}]}}`, "source_invalid"},
		{"missing data", `{"730":{"success":true}}`, "source_invalid"},
		{"null data", `{"730":{"success":true,"data":null}}`, "source_invalid"},
		{"other id", `{"730":{"success":true,"data":{"steam_appid":731}}}`, "source_invalid"},
		{"full", strings.NewReplacer("800", "1000", ":20}", ":0}").Replace(price), "priced"},
		{"free", `{"730":{"success":true,"data":{"is_free":true}}}`, "confirmed_empty"},
		{"unreleased", `{"730":{"success":true,"data":{"release_date":{"coming_soon":true}}}}`, "confirmed_empty"},
		{"unavailable", `{"730":{"success":false}}`, "price_unavailable"},
		{"currency", strings.Replace(price, "HKD", "USD", 1), "source_invalid"},
		{"wrong key", strings.Replace(price, "730", "731", 1), "source_invalid"},
		{"ambiguous", strings.Replace(price, "{", `{"731":{},`, 1), "source_invalid"},
		{"amount", strings.Replace(price, "800", "1100", 1), "source_invalid"},
		{"discount range", strings.Replace(price, ":20}", ":101}", 1), "source_invalid"},
	} {
		calls := 0
		res, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.RequestURI() != "/api/appdetails?appids=730&cc=HK&filters=price_overview&l=schinese" {
				t.Fatal(r.URL.RequestURI())
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
		}))
		if err != nil || calls != 1 || len(res.Sections) != 1 || res.Sections[0].Kind != "price" {
			t.Fatalf("%s: calls=%d err=%v", tc.name, calls, err)
		}
		s := res.Sections[0]
		if _, err := Normalize(req, res); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		switch tc.state {
		case "source_invalid", "price_unavailable":
			if res.State != "failed" || res.Code != tc.state || len(s.Data) > 0 {
				t.Fatalf("%s: %+v", tc.name, res)
			}
		case "confirmed_empty":
			if res.State != "succeeded" || s.State != "confirmed_empty" || s.Evidence != "price_unavailable" || strings.Contains(string(s.Data), "amounts") {
				t.Fatalf("%s: %+v", tc.name, res)
			}
		default:
			if res.State != "succeeded" || s.State != "present" || !strings.Contains(string(s.Data), `"state":"`+tc.state+`"`) {
				t.Fatalf("%s: %+v", tc.name, res)
			}
			res.Sections[0].Data = []byte(strings.Replace(string(res.Sections[0].Data), "HKD", "USD", 1))
			if _, err = Normalize(req, res); err == nil {
				t.Fatal("Center accepted wrong currency")
			}
		}
	}
	for _, market := range []string{"US", "CN", "ZZ"} {
		req.Scope.Market = market
		if MaxRequests(req) != 0 {
			t.Fatalf("independent %s price work allowed", market)
		}
	}
	req.Scope.Market = "TR"
	us := strings.NewReplacer("HKD", "USD", `"final":800`, `"final":800,"final_formatted":"$8.00"`).Replace(price)
	res, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(us)), Request: r}, nil
	}))
	if err != nil || res.Code != "source_invalid" {
		t.Fatal("accepted unverified regional USD", res, err)
	}
}
