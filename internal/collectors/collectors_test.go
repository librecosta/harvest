package collectors

import (
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/librecosta/harvest/internal/egress"
	"golang.org/x/net/dns/dnsmessage"
)

type fixtureClient func(*http.Request) (*http.Response, error)

func (f fixtureClient) Do(r *http.Request) (*http.Response, error) { return f(r) }

func response(r *http.Request, status int, mime, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {mime}},
		Proto: "HTTP/1.1", Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

func TestSteamDetailsOneRequestAndNoDisplayCaps(t *testing.T) {
	var screenshots, movies []string
	for i := range 35 {
		screenshots = append(screenshots, fmt.Sprintf(`{"id":%d,"path_thumbnail":"https://cdn.steamstatic.com/t%d.jpg","path_full":"https://cdn.steamstatic.com/f%d.jpg"}`, i, i, i))
	}
	for i := range 14 {
		movies = append(movies, fmt.Sprintf(`{"id":%d,"name":"Preview","dash_h264":"https://cdn.steamcontent.com/%d.mpd","hls_h264":"https://cdn.steamcontent.com/%d.m3u8"}`, 9007199254740993+i, i, i))
	}
	payload := fmt.Sprintf(`{"440":{"success":true,"data":{"steam_appid":440,"name":"Test Game","is_free":true,"detailed_description":%q,"about_the_game":"About text","screenshots":[%s],"movies":[%s]}}}`,
		strings.Repeat("description ", 1000), strings.Join(screenshots, ","), strings.Join(movies, ","))
	req := Request{Provider: "steam", Kind: "steam.details", Key: "440", Scope: Scope{Language: "english", Market: "CN", EgressRegion: "hk"}}
	calls := 0
	result, err := Collect(t.Context(), req, fixtureClient(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" || r.URL.String() != "https://store.steampowered.com/api/appdetails?appids=440&cc=CN&l=english" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL)
		}
		return response(r, 200, "application/json", payload), nil
	}))
	if err != nil || result.State != "succeeded" || calls != 1 || len(result.Sections) != 4 || MaxRequests(req) != 1 {
		t.Fatalf("expected one call and four sections, got %+v, %d calls, error %v", result, calls, err)
	}
	var media struct {
		Screenshots []jsontext.Value `json:"screenshots"`
		Movies      []jsontext.Value `json:"movies"`
		Truncated   bool             `json:"truncated"`
	}
	if err = json.Unmarshal(result.Sections[2].Data, &media); err != nil || len(media.Screenshots) != len(screenshots) ||
		len(media.Movies) != len(movies) || media.Truncated || !strings.Contains(string(media.Movies[0]), `"movie_id":"9007199254740993"`) ||
		!strings.Contains(string(media.Movies[0]), "hls_h264") || !strings.Contains(string(media.Movies[0]), "dash_h264") ||
		!strings.Contains(string(result.Sections[3].Data), strings.Repeat("description ", 500)) {
		t.Fatalf("rich details or media lost coverage: movies=%d, screenshots=%d, truncated=%t, error=%v", len(media.Movies), len(media.Screenshots), media.Truncated, err)
	}
	original := result.Sections[2].SemanticHash
	result.Sections[2].SemanticHash = "forged"
	normalized, err := Normalize(req, result)
	if err != nil || original == "" || normalized.Sections[2].SemanticHash != original {
		t.Fatalf("normalizer did not derive its own semantic hash: %v", err)
	}
	result.Sections[0].Kind = "other"
	if _, err := Normalize(req, result); !errors.Is(err, ErrResult) {
		t.Fatalf("accepted unregistered section: %v", err)
	}
}

func TestSteamPlayersDistinguishesZeroFromFailure(t *testing.T) {
	req := Request{Provider: "steam", Kind: "steam.players", Key: "440"}
	for _, tc := range []struct {
		body, state string
	}{
		{`{"response":{"player_count":0,"result":1}}`, "succeeded"},
		{`{"response":{"result":1}}`, "failed"},
		{`{"response":{"player_count":0,"result":0}}`, "failed"},
	} {
		result, err := Collect(t.Context(), req, fixtureClient(func(r *http.Request) (*http.Response, error) {
			return response(r, 200, "application/json", tc.body), nil
		}))
		if err != nil || result.State != tc.state || len(result.Sections) != 1 {
			t.Fatalf("unclear players outcome for %s: %+v, error %v", tc.body, result, err)
		}
		section := result.Sections[0]
		if tc.state == "succeeded" && !strings.Contains(string(section.Data), `"player_count":0`) ||
			tc.state == "failed" && len(section.Data) != 0 {
			t.Fatalf("players value and network status conflated: %+v", section)
		}
	}
}

func TestSteamAssetsAndEventsPreserveProviderFacts(t *testing.T) {
	const digest = "0508d712ca859e3ef0921a32c49088ccfb05b0a0"
	for _, tc := range []struct {
		req       Request
		uri       string
		payload   string
		fragments []string
	}{
		{
			Request{Provider: "steam", Kind: "steam.assets", Key: "440", Scope: Scope{Language: "schinese", Market: "US"}},
			"/IStoreBrowseService/GetItems/v1/",
			`{"response":{"store_items":[{"item_type":0,"id":440,"visible":true,"success":1,"assets":{"asset_url_format":"steam/apps/440/${FILENAME}?t=123","library_capsule":"` + digest + `/normal.jpg","library_capsule_2x":"` + digest + `/double.jpg"}}]}}`,
			[]string{"library_capsule", "library_capsule_2x", "normal.jpg", "double.jpg", "zh-cn"},
		},
		{
			Request{Provider: "steam", Kind: "steam.events", Key: "730", Scope: Scope{Language: "schinese"}},
			"/events/ajaxgetadjacentpartnerevents",
			`{"success":1,"events":[{"appid":730,"gid":"9007199254740993","published":1,"hidden":0,"announcement_body":{"gid":"9007199254740994","event_gid":"9007199254740993","language":0,"headline":"Update","body":"[b]Full body[/b]","posttime":1795474927,"commentcount":0}}]}`,
			[]string{"9007199254740993", "9007199254740994", "fallback", "Full body"},
		},
	} {
		calls := 0
		result, err := Collect(t.Context(), tc.req, fixtureClient(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Path != tc.uri {
				t.Fatalf("unexpected %s request %v", tc.req.Kind, r.URL)
			}
			return response(r, 200, "application/json", tc.payload), nil
		}))
		if err != nil || result.State != "succeeded" || len(result.Sections) != 1 || calls != 1 {
			t.Fatalf("unexpected %s result %+v (%v) after %d requests", tc.req.Kind, result, err, calls)
		}
		for _, part := range tc.fragments {
			if !strings.Contains(string(result.Sections[0].Data), part) {
				t.Errorf("%s lost %q in %s", tc.req.Kind, part, result.Sections[0].Data)
			}
		}
	}
}

func TestWebDNSCanonicalQueryAndConfirmedEmpty(t *testing.T) {
	req := Request{Provider: "web", Kind: "web.dns", Key: "Example.com.", Params: jsontext.Value(`{"types":["AAAA","A","A"]}`)}
	calls := 0
	result, err := Collect(t.Context(), req, fixtureClient(func(r *http.Request) (*http.Response, error) {
		calls++
		raw, decodeErr := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("dns"))
		var message dnsmessage.Message
		if r.URL.Host != "dns.google" || r.URL.Path != "/dns-query" || r.Method != "GET" ||
			decodeErr != nil || message.Unpack(raw) != nil || len(message.Questions) != 1 ||
			message.Questions[0].Name.String() != "example.com." {
			t.Fatalf("unexpected DoH request %v", r.URL)
		}
		message.Header.Response, message.Header.RecursionAvailable = true, true
		raw, err := message.Pack()
		if err != nil {
			t.Fatal(err)
		}
		return response(r, 200, "application/dns-message", string(raw)), nil
	}))
	if err != nil || result.State != "succeeded" || len(result.Sections) != 2 || calls != 2 || MaxRequests(req) != 2 {
		t.Fatalf("unexpected DNS result %+v (%v) after %d requests", result, err, calls)
	}
	for _, s := range result.Sections {
		if s.State != "confirmed_empty" || s.Evidence != "dns_response" || s.Dimensions["resolver"] != "google-public-dns" ||
			!strings.Contains(string(s.Data), `"domain":"example.com"`) {
			t.Errorf("lost confirmed-empty DNS evidence: %+v", s)
		}
	}
}

func TestWebAssetsDeriveSameOriginManifest(t *testing.T) {
	req := Request{Provider: "web", Kind: "web.assets", Key: "http://fixture.example.net"}
	calls := make([]string, 0)
	result, err := Collect(t.Context(), req, fixtureClient(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		switch r.URL.Path {
		case "/":
			return response(r, 200, "text/html", `<!doctype html><title>Example</title>
<link rel="icon" href="http://unrelated.example.net/icon.svg"><link rel="icon" href="/local.svg"><link rel="manifest" href="/site.webmanifest">`), nil
		case "/local.svg":
			return response(r, 200, "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"><path d="M0 0L16 16"/></svg>`), nil
		case "/site.webmanifest":
			return response(r, 200, "application/manifest+json", `{"name":"Example","start_url":"/"}`), nil
		default:
			t.Fatalf("unexpected asset fetch %s", r.URL)
			return nil, egress.ErrPolicy
		}
	}))
	if err != nil || result.State != "succeeded" || len(result.Sections) != 2 || len(calls) != 3 {
		t.Fatalf("unexpected assets result %+v, %v, calls %v", result, err, calls)
	}
	if _, err = Normalize(req, result); err != nil {
		t.Fatalf("center rejected acquired assets: %v", err)
	}
	req.Key = "http://127.0.0.1"
	if _, err := Collect(t.Context(), req, fixtureClient(func(*http.Request) (*http.Response, error) {
		t.Fatal("private destination reached executor")
		return nil, nil
	})); !errors.Is(err, ErrRequest) {
		t.Fatalf("accepted private target: %v", err)
	}
}
