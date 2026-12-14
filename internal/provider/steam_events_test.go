package provider

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
)

const eventsExample = `{"success":1,"events":[{"appid":730,"gid":"9007199254740993","published":1,"hidden":0,"announcement_body":{"gid":"9007199254740994","event_gid":"9007199254740993","language":0,"headline":"Update","body":"[b]Full[/b]","posttime":1795474927,"commentcount":0}},{"appid":730,"gid":"9007199254740995","published":1,"announcement_body":{"gid":"9007199254740996","event_gid":"9007199254740995","language":6,"headline":"更新","body":"[b]中文版[/b]","posttime":1795474927}}]}`

func TestSteamEventsSDKAndProjection(t *testing.T) {
	task := steamMediaTask("730")
	task.Kind = SteamEvents
	task.Params = []byte(`{"language":"schinese"}`)
	task.Scope.Locale, task.Scope.Region = "zh-cn", ""
	calls := 0
	res := acquireSteamEvents(t.Context(), task, browseTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Host == "api.steampowered.com" {
			if r.URL.RequestURI() != (EventWindow{}).newsURI("730") {
				t.Fatalf("unexpected announcement request %s", r.URL)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"appnews":{"appid":730,"newsitems":[{"appid":730,"title":"Update","date":1795474927,"feedname":"steam_community_announcements","author":"Steam Author"}]}}`)), Request: r}, nil
		}
		if r.Method != "GET" || r.URL.Host != "store.steampowered.com" ||
			r.URL.RequestURI() != SteamRequestURI(SteamEvents, "730", task.Params) ||
			r.URL.Query().Get("lang_list") != "6_0" || r.URL.Query().Get("count_after") != "4" {
			t.Fatalf("wrong request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(eventsExample)), Request: r}, nil
	}))
	if calls != 2 || res.State != "succeeded" {
		t.Fatalf("calls=%d result=%s", calls, res.State)
	}
	page, err := ResultObject[steamEventPage](res.Sections[0].Data)
	if err != nil || len(page.Events) != 2 || page.Events[0].Author != "Steam Author" || page.Events[1].Author != "" || page.Events[0].LanguageState != "fallback" ||
		page.Events[1].LanguageState != "declared_match" || page.Events[0].Comments == nil || *page.Events[0].Comments != 0 ||
		page.Events[1].Comments != nil || page.Events[0].EventGID == page.Events[0].AnnouncementGID {
		t.Fatalf("source facts lost: %+v", page)
	}
}

func TestSteamEventsPageQuarantine(t *testing.T) {
	mixed := strings.Replace(eventsExample, `"appid":730`, `"appid":440`, 1)
	page, verified, _ := readSteamEventPage([]byte(mixed), 730, "en", RecentEvents)
	if verified || len(page.Events) != 1 || len(page.Diagnostics) != 1 || page.Diagnostics[0].Code != "identity_invalid" {
		t.Fatalf("foreign app was not isolated: %+v", page)
	}
	long := strings.Replace(eventsExample, "[b]Full[/b]", strings.Repeat("x", steamEventsBodyBytes+1), 1)
	page, verified, _ = readSteamEventPage([]byte(long), 730, "en", RecentEvents)
	if verified || !page.Truncated || len(page.Events) != 1 || page.Diagnostics[0].Code != "field_budget" {
		t.Fatalf("long article did not preserve good sibling: %+v", page.Diagnostics)
	}
	page, verified, code := readSteamEventPage([]byte(`{"success":1,"events":[]}`), 730, "en", RecentEvents)
	if verified || code != "" || len(page.Events) != 0 || len(page.Diagnostics) != 0 {
		t.Fatal("explicit empty page was not distinguished")
	}
	_, _, code = readSteamEventPage([]byte(`{"success":0,"events":[]}`), 730, "en", RecentEvents)
	if code != "steam_unavailable" {
		t.Fatalf("failed source was confused with empty: %s", code)
	}
}

func TestSteamEventResultCoverage(t *testing.T) {
	mixed := strings.Replace(eventsExample, `"appid":730`, `"appid":440`, 1)
	bad := strings.ReplaceAll(eventsExample, `"appid":730`, `"appid":440`)
	req := Request{Provider: "steam", Kind: SteamEvents, Key: "730", Scope: Conditions{Language: "en"}}
	for _, tc := range []struct{ body, state, section string }{
		{eventsExample, "succeeded", "present"}, {mixed, "partial", "present"},
		{bad, "failed", "invalid"}, {`{"success":1,"events":[]}`, "succeeded", "confirmed_empty"},
	} {
		result, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(tc.body)), Request: r}, nil
		}))
		if err != nil || result.State != tc.state || len(result.Sections) != 1 || result.Sections[0].State != tc.section {
			t.Fatalf("got %s/%v, want %s/%s: %v", result.State, result.Sections, tc.state, tc.section, err)
		}
		if tc.state == "partial" {
			result.State, result.Code = "succeeded", ""
			if _, err := Normalize(req, result); err == nil {
				t.Fatal("Center accepted a partial page as complete")
			}
		}
	}
}

func TestSteamEventRecordIdentityAndLongArticles(t *testing.T) {
	raw := strings.Replace(eventsExample, "[b]Full[/b]", strings.Repeat("article text ", 3200), 1)
	raw = strings.ReplaceAll(raw, "9007199254740995", "9007199254740993")
	raw = strings.ReplaceAll(raw, "9007199254740996", "9007199254740994")
	task := steamMediaTask("730")
	task.Kind = SteamEvents
	project := func(input, language string) []SteamEventRecord {
		t.Helper()
		task.Scope.Locale = language
		page, verified, reason := readSteamEventPage([]byte(input), 730, language, RecentEvents)
		if !verified || reason != "" || len(page.Events) != 2 || page.Truncated {
			t.Fatalf("lost one locale variant for the same article: %t %q (%d records)", verified, reason, len(page.Events))
		}
		wire, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		wire, _, err = normalizeSteamEvents(task, steamScope(task, "events"), "present", wire)
		if err != nil {
			t.Fatalf("rejected a valid long article: %v", err)
		}
		records, err := SteamEventRecords("730", wire)
		if err != nil {
			t.Fatal(err)
		}
		return records
	}
	first := project(raw, "en")
	later := project(strings.Replace(raw, "commentcount\":0", "commentcount\":7", 1), "zh-cn")
	if first[0].AnnouncementGID != first[1].AnnouncementGID || first[0].Language != "0" || first[1].Language != "6" ||
		!bytes.Equal(first[0].Article, later[0].Article) || !strings.Contains(string(later[0].Article), strings.Repeat("article text ", 2000)) {
		t.Fatal("requested locale or interaction changed the stable article content")
	}
	if later[0].Interactions.Comments == nil || *later[0].Interactions.Comments != 7 ||
		bytes.Contains(later[0].Article, []byte("comment_count")) || bytes.Contains(later[0].Article, []byte("language_state")) {
		t.Fatal("interaction or request attribution leaked into article content")
	}
}

func TestSteamLegacyAnnouncement(t *testing.T) {
	raw := []byte(`{"success":1,"events":[
		{"gid":0,"appid":434000,"event_type":28,"published":true,"announcement_body":{"gid":"100","event_gid":"0","headline":"News","body":"Valid article","language":0}},
		{"gid":0,"appid":434000,"event_type":28,"published":false,"announcement_body":{"gid":"101","event_gid":"0","headline":"Another news item","body":"Another valid article","language":0}}
	]}`)
	page, complete, code := readSteamEventPage(raw, 434000, "en", RecentEvents)
	if !complete || code != "" || len(page.Events) != 2 || page.Events[0].EventGID != "0" || page.Events[1].EventGID != "0" ||
		page.Events[0].Published == nil || !*page.Events[0].Published || page.Events[1].Published == nil || *page.Events[1].Published {
		t.Fatalf("legacy announcement lost its identity or published state: %+v", page)
	}
	data, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	task := SourceRequest{ExternalKey: "434000", Scope: Scope{Locale: "en"}}
	if _, _, err := normalizeSteamEvents(task, SectionScope{Kind: "events"}, "present", data); err != nil {
		t.Fatal(err)
	}
	records, err := SteamEventRecords("434000", data)
	if err != nil || len(records) != 2 || records[0].AnnouncementGID != "100" || records[1].AnnouncementGID != "101" {
		t.Fatalf("legacy announcements did not produce distinct articles: %v", err)
	}
}

func TestEventWindowAndAttributionBudget(t *testing.T) {
	const anchor = "9007199254740994"
	req := Request{Provider: "steam", Key: "730", Kind: SteamEvents, Scope: Conditions{Language: "schinese", Window: EventWindow{History: true, Anchor: anchor, Count: 15, EndDate: 1795474928}}}
	for _, tc := range []struct {
		body string
		news bool
	}{
		{strings.Replace(eventsExample, `"language":6`, `"language":0`, 1), true},
		{strings.ReplaceAll(eventsExample, `"language":0`, `"language":6`), false},
		{strings.Split(eventsExample, `},{"appid"`)[0] + `}]}`, false},
	} {
		calls := 0
		result, err := Collect(t.Context(), req, browseTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			expected := "/events/ajaxgetadjacentpartnerevents?appid=730&count_after=15&count_before=0&gidannouncement=" + anchor + "&lang_list=6_0"
			body := tc.body
			if calls == 2 {
				expected = "/ISteamNews/GetNewsForApp/v2/?appid=730&count=32&enddate=1795474928&feeds=steam_community_announcements&maxlength=1"
				body = `{"appnews":{"appid":730,"newsitems":[]}}`
			}
			if r.URL.RequestURI() != expected {
				t.Errorf("URI %s", r.URL.RequestURI())
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}))
		if err != nil || result.State != "succeeded" || calls > 2 || (calls == 2) != tc.news {
			t.Fatalf("calls=%d state=%s err=%v", calls, result.State, err)
		}
	}
}

func TestEventResponseBudget(t *testing.T) {
	request := Request{Provider: "steam", Kind: SteamEvents, Key: "730", Scope: Conditions{Language: "english", Window: EventWindow{History: true, Count: EventPageSize}}}
	result, err := Collect(t.Context(), request, browseTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.RequestURI() != "/events/ajaxgetadjacentpartnerevents?appid=730&count_after=16&count_before=0&lang_list=0" {
			t.Fatal(r.URL.RequestURI())
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: steamStorefrontBodyBytes + 1, Body: http.NoBody, Request: r}, nil
	}))
	if err != nil || result.State != "failed" || result.Code != "source_incomplete" {
		t.Fatalf("budget not distinguishable: %s %s %v", result.State, result.Code, err)
	}
}
