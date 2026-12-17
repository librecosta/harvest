package provider

import (
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSteamStoreSidebar(t *testing.T) {
	const start = `<link rel="canonical" href="https://store.steampowered.com/app/570840/Nekojishi/">
 <a class="linkbar" href="https://copy.example">Visit the website</a>
 <div id="appDetailsUnderlinedLinks"><div id="genresAndManufacturer"></div><div class="details_block">`
	const end = `<a class="linkbar responsive_chevron_right" href="https://steamcommunity.com/app/570840/discussions/">Discuss</a></div></div>`
	const links = `<a class="linkbar" href="https://steamcommunity.com/linkfilter/?u=https%3A%2F%2Fnekojishi.games%2F">Visit the website <img></a>
 <a class="linkbar" href="https://nekojishi.games/">Visit the website</a>
 <a class="linkbar" href="https://example.org/manual">View the manual</a>
 <a class="linkbar" href="https://example.org/policy">View privacy policy</a>
 <div class="linkbar"><span class="social_account">QQ 1234</span></div>
 <a class="linkbar" href="https://steamcommunity.com/linkfilter/?url=https%3A%2F%2Fsocial.example%2Fa%3Fb%3D1%26c%3D%252B"><svg></svg><span class="social_account">New Network</span></a>
 <a class="linkbar" href="https://x.com/NekojishiTW"><span class="social_account">X</span></a>`
	req := Request{Provider: "steam", Kind: SteamLinks, Key: "570840"}
	op, _, err := prepare(req)
	if err != nil || op.Network.FixedPath != "/app/570840/" || MaxRequests(req) != 2 || op.Class != SteamStorefront {
		t.Fatal("wrong destination or budget", err)
	}
	for _, tc := range []struct {
		status int
		body   string
		count  int
	}{
		{200, start + links + end, 3}, {200, start + end, 0}, {200, "Age gate", -1}, {302, "", -1}, {429, "", -1},
		{200, start + links, -1}, {200, strings.Replace(start, "570840", "570841", 1) + end, -1},
		{200, start + strings.Replace(links, "https://x.com/NekojishiTW", "javascript:bad", 1) + end, -1},
	} {
		calls := 0
		result, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.Method != "GET" || r.URL.String() != "https://store.steampowered.com/app/570840/" || r.Header.Get("Accept-Language") != "en" {
				t.Fatal(r.URL)
			}
			header := http.Header{"Content-Type": {"text/html"}}
			if tc.status == 302 {
				header.Set("Location", "https://store.steampowered.com/agecheck/app/570840/")
			}
			return &http.Response{StatusCode: tc.status, Header: header, Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
		}))
		if err != nil || calls != 1 || len(result.Sections) != 1 {
			t.Fatalf("code=%d calls=%d result=%+v err=%v", tc.status, calls, result, err)
		}
		if _, err := Normalize(req, result); err != nil {
			t.Fatal(err)
		}
		s := result.Sections[0]
		if tc.status == 302 && result.Code != "upstream_blocked" {
			t.Fatal("age check was not distinguished", result)
		}
		if tc.count < 0 {
			if s.State == "present" || len(s.Data) != 0 || result.Code == "" {
				t.Fatal("failed page became empty", result)
			}
			continue
		}
		var got steamStoreLinks
		if json.Unmarshal(s.Data, &got) != nil || s.State != "present" || got.Links == nil || len(got.Links) != tc.count {
			t.Fatal(string(s.Data))
		}
		if tc.count > 0 && (got.Links[0].URL != "https://nekojishi.games/" || got.Links[1].Platform != "New Network" || got.Links[1].URL != "https://social.example/a?b=1&c=%2B" || got.Links[2].URL != "https://x.com/NekojishiTW") {
			t.Fatal(got.Links)
		}
	}
}
