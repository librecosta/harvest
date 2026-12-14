package provider

import (
	"context"
	stdjson "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofurry/steam-go/api/steamnews"
	"github.com/gofurry/steam-go/web/storefront"
	"github.com/librecosta/harvest/internal/egress"
)

const (
	SteamEvents          = "steam.events"
	steamNewsPath        = "/ISteamNews/GetNewsForApp/v2/"
	steamNewsCount       = 16
	steamNewsFeed        = "steam_community_announcements"
	steamEventsPath      = "/events/ajaxgetadjacentpartnerevents"
	steamEventsDataBytes = 480 << 10
	steamEventsBodyBytes = 128 << 10
	RecentEvents         = 4
	EventPageSize        = 16
	steamEventsEmpty     = "empty_events"
)

// EventWindow is frozen by Center. A zero window is the regular recent request.
type EventWindow struct {
	History bool   `json:"history,omitzero"`
	Anchor  string `json:"anchor,omitempty"`
	Count   int    `json:"count,omitzero"`
	EndDate int64  `json:"enddate,omitzero"`
}

func (w EventWindow) Limit() int {
	if w.Count == 0 {
		return RecentEvents
	}
	if w.Anchor != "" {
		return w.Count + 1
	}
	return w.Count
}

type steamEventsParams struct {
	EventWindow
	Language string `json:"language"`
}

func normalizeSteamEventsParams(raw jsontext.Value) (jsontext.Value, error) {
	p, err := Object[steamEventsParams](raw)
	p.Language = steamLanguage(p.Language)
	if p.Count < 0 || p.Count > EventPageSize || p.Limit() > EventPageSize ||
		p.EndDate < 0 || p.EndDate > 4102444801 || p.Anchor == "" && p.EndDate != 0 ||
		p.Anchor != "" && (!steamEventID(p.Anchor) || p.Count == 0) {
		return nil, ErrRequest
	}
	if err != nil || p.Language == "" {
		return nil, errors.New("invalid Store Events language")
	}
	return json.Marshal(p)
}

func steamEventsOptions(raw jsontext.Value) (storefront.GetAdjacentPartnerEventsOptions, bool) {
	p, err := Object[steamEventsParams](raw)
	options := storefront.GetAdjacentPartnerEventsOptions{CountBefore: 1, CountAfter: RecentEvents, LanguageList: "0"}
	if p.Count > 0 {
		options.CountBefore, options.CountBeforeSet, options.CountAfter = 0, true, p.Count
		if p.Anchor != "" {
			options.AnnouncementGID, _ = strconv.ParseUint(p.Anchor, 10, 64)
		}
	}
	switch p.Language {
	case "english":
	case "schinese":
		options.LanguageList = "6_0"
	default:
		return options, false
	}
	return options, err == nil
}

func steamEventsURI(app string, raw jsontext.Value) string {
	options, ok := steamEventsOptions(raw)
	if !ok {
		return ""
	}
	query := url.Values{
		"appid": {app}, "count_before": {strconv.Itoa(options.CountBefore)},
		"count_after": {strconv.Itoa(options.CountAfter)}, "lang_list": {options.LanguageList},
	}
	if options.AnnouncementGID != 0 {
		query.Set("gidannouncement", strconv.FormatUint(options.AnnouncementGID, 10))
	}
	return steamEventsPath + "?" + query.Encode()
}

func (w EventWindow) news() *steamnews.GetNewsForAppOptions {
	opts := &steamnews.GetNewsForAppOptions{Count: steamNewsCount, MaxLength: 1, Feeds: []string{steamNewsFeed}}
	if w.Count != 0 {
		opts.Count = 32
	}
	if w.EndDate > 0 {
		opts.EndDate = time.Unix(w.EndDate, 0)
	}
	return opts
}

func (w EventWindow) newsURI(app string) string {
	opts := w.news()
	q := url.Values{"appid": {app}, "count": {strconv.Itoa(int(opts.Count))}, "feeds": {steamNewsFeed}, "maxlength": {"1"}}
	if w.EndDate > 0 {
		q.Set("enddate", strconv.FormatInt(w.EndDate, 10))
	}
	return steamNewsPath + "?" + q.Encode()
}

func steamEventsOperation() Operation {
	return Operation{
		Kind: SteamEvents, Class: SteamStorefront, NormalizeSource: steamApp,
		NormalizeParams: normalizeSteamEventsParams, Execute: acquireSteamEvents,
		Network: &egress.Source{Steam: true, AllowDirect: true, RequireRegion: true, Origins: []string{steamStore, steamAPI},
			FixedPath: steamEventsPath, SteamSupplementPath: steamNewsPath, MaxRequests: 2, MaxBodyBytes: steamStorefrontBodyBytes,
			ContentTypes: []string{"application/json", "text/json", "text/javascript"}},
		Policy: &ResultPolicy{MaxDataBytes: steamEventsDataBytes,
			Scopes:              func(t SourceRequest) []SectionScope { return []SectionScope{steamScope(t, "events")} },
			NormalizeScopedData: normalizeSteamEvents, EmptyEvidence: steamEventsEmpty,
			DiagnosticEvidence: append(slices.Clone(webDiagnostics), "source_invalid", "source_incomplete", "source_redirect",
				"steam_unavailable", "upstream_unavailable", "upstream_blocked"),
		},
	}
}

type steamEventWire struct {
	AppID          uint32         `json:"appid"`
	GID            jsontext.Value `json:"gid"`
	Clan           string         `json:"clan_steamid"`
	JSONData       jsontext.Value `json:"jsondata"`
	Type           *int           `json:"event_type"`
	Name           string         `json:"event_name"`
	Start          *int64         `json:"rtime32_start_time"`
	End            *int64         `json:"rtime32_end_time"`
	Created        *int64         `json:"rtime_created"`
	Modified       *int64         `json:"rtime32_last_modified"`
	Published      jsontext.Value `json:"published"`
	Hidden         *int           `json:"hidden"`
	Unlisted       *int           `json:"unlisted"`
	Forum          string         `json:"forum_topic_id"`
	NewsPost       string         `json:"news_post_gid"`
	ServerPassword string         `json:"server_password"`
	Comments       *int           `json:"comment_count"`
	VotesUp        *int           `json:"votes_up"`
	VotesDown      *int           `json:"votes_down"`
	Announcement   *struct {
		GID       string         `json:"gid"`
		ClanID    jsontext.Value `json:"clanid"`
		Event     string         `json:"event_gid"`
		Headline  string         `json:"headline"`
		Body      *string        `json:"body"`
		URL       string         `json:"url"`
		Forum     string         `json:"forum_topic_id"`
		Post      *int64         `json:"posttime"`
		Update    *int64         `json:"updatetime"`
		Language  *int           `json:"language"`
		Tags      []string       `json:"tags"`
		Comments  *int           `json:"commentcount"`
		VotesUp   *int           `json:"voteupcount"`
		VotesDown *int           `json:"votedowncount"`
		Hidden    *int           `json:"hidden"`
		Banned    *int           `json:"banned"`
	} `json:"announcement_body"`
}

type steamEvent struct {
	EventGID        string   `json:"event_gid"`
	AnnouncementGID string   `json:"announcement_gid"`
	ForumTopicID    string   `json:"forum_topic_id,omitempty"`
	ClanID          string   `json:"clan_steam_id,omitempty"`
	Type            *int     `json:"event_type,omitzero"`
	Name            string   `json:"event_name"`
	Headline        string   `json:"headline"`
	Body            string   `json:"raw_body"`
	CoverURL        string   `json:"cover_url,omitempty"`
	Author          string   `json:"author,omitempty"`
	OriginalURL     string   `json:"original_url,omitempty"`
	URL             string   `json:"url"`
	Language        *int     `json:"language,omitzero"`
	LanguageState   string   `json:"language_state,omitempty"`
	Published       *bool    `json:"published,omitzero"`
	Hidden          bool     `json:"hidden"`
	Tags            []string `json:"tags"`
	Comments        *int     `json:"comment_count,omitzero"`
	VotesUp         *int     `json:"vote_up_count,omitzero"`
	VotesDown       *int     `json:"vote_down_count,omitzero"`
	Post            *int64   `json:"post_time,omitzero"`
	Update          *int64   `json:"update_time,omitzero"`
	Start           *int64   `json:"start_time,omitzero"`
	End             *int64   `json:"end_time,omitzero"`
	Created         *int64   `json:"created_time,omitzero"`
	Modified        *int64   `json:"modified_time,omitzero"`
}

type steamEventsDiagnostic struct {
	EventGID string `json:"event_gid,omitempty"`
	Code     string `json:"code"`
}

type steamEventPage struct {
	AppID           uint32                  `json:"app_id"`
	RequestedLocale string                  `json:"requested_locale"`
	Events          []steamEvent            `json:"events"`
	Diagnostics     []steamEventsDiagnostic `json:"diagnostics,omitempty"`
	Truncated       bool                    `json:"truncated"`
}

// SteamEventInteractions contains only currently observed interaction facts.
// A missing counter has no authority to erase a previously observed value.
type SteamEventInteractions struct {
	Comments  *int `json:"comment_count,omitzero"`
	VotesUp   *int `json:"vote_up_count,omitzero"`
	VotesDown *int `json:"vote_down_count,omitzero"`
}

type SteamEventRecord struct {
	Author          string
	AnnouncementGID string
	Language        string
	Article         jsontext.Value
	Interactions    SteamEventInteractions
}

// SteamEventRecords projects the validated V2 page to independently changing
// article bodies and counters. Requested locale is diagnostic; a fallback
// response and a direct response for the same language use the same identity.
func SteamEventRecords(app string, raw jsontext.Value) ([]SteamEventRecord, error) {
	page, err := ResultObject[steamEventPage](raw)
	if err != nil || len(raw) > steamEventsDataBytes || strconv.FormatUint(uint64(page.AppID), 10) != app ||
		len(page.Events) > EventPageSize {
		return nil, errors.New("invalid Store Events page")
	}
	records := make([]SteamEventRecord, 0, len(page.Events))
	for _, item := range page.Events {
		record := SteamEventRecord{Author: item.Author, AnnouncementGID: item.AnnouncementGID, Language: steamEventLanguage(item.Language),
			Interactions: SteamEventInteractions{item.Comments, item.VotesUp, item.VotesDown}}
		item.LanguageState, item.Comments, item.VotesUp, item.VotesDown = "", nil, nil, nil
		item.Tags = sortedUnique(slices.Clone(item.Tags))
		record.Article, err = json.Marshal(item)
		if err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, nil
}

func steamEventLanguage(language *int) string {
	if language == nil {
		return "unknown"
	}
	return strconv.Itoa(*language)
}

func steamEventKey(item steamEvent) string {
	return item.AnnouncementGID + "/" + steamEventLanguage(item.Language)
}

func (item steamEvent) announcement(app uint32) storefront.PartnerEvent {
	return storefront.PartnerEvent{AppID: app, GID: item.EventGID, ClanSteamID: item.ClanID,
		AnnouncementBody: storefront.PartnerAnnouncementBody{EventGID: item.EventGID, GID: item.AnnouncementGID, URL: item.OriginalURL}}
}

func steamEventID(s string) bool {
	id, err := strconv.ParseUint(s, 10, 64)
	return err == nil && id > 0 && strconv.FormatUint(id, 10) == s
}

func flagged(v *int) bool { return v != nil && *v != 0 }

func firstKnown[T any](a, b *T) *T {
	if a != nil {
		return a
	}
	return b
}

func readSteamEventPage(raw []byte, appID uint32, locale string, limit int) (steamEventPage, bool, string) {
	page := steamEventPage{AppID: appID, RequestedLocale: locale, Events: []steamEvent{}}
	var e struct {
		Success *int              `json:"success"`
		Events  *[]jsontext.Value `json:"events"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return page, false, "source_invalid"
	}
	if e.Success == nil || *e.Success != 1 || e.Events == nil {
		return page, false, "steam_unavailable"
	}
	verified := len(*e.Events) > 0 && len(*e.Events) <= limit
	seen := make(map[string]bool)
	for i, data := range *e.Events {
		if i == limit {
			page.Diagnostics = append(page.Diagnostics, steamEventsDiagnostic{Code: "event_limit"})
			page.Truncated = true
			break
		}
		var raw steamEventWire
		var gid string
		if err := json.Unmarshal(data, &raw); err == nil {
			gid = decodeSteamNumericID(raw.GID, true)
		}
		item, code := projectSteamEvent(raw, gid, appID, locale)
		key := steamEventKey(item)
		if code == "" && seen[key] {
			code = "duplicate_event"
		}
		if code == "" {
			wire, err := json.Marshal(item)
			if err != nil || len(wire) > 160<<10 {
				code = "event_budget"
			} else {
				page.Events = append(page.Events, item)
				wire, err = json.Marshal(page)
				if err != nil || len(wire) > steamEventsDataBytes-4096 {
					page.Events = page.Events[:len(page.Events)-1]
					code = "page_budget"
				} else {
					seen[key] = true
				}
			}
		}
		if code != "" {
			verified = false
			page.Diagnostics = append(page.Diagnostics, steamEventsDiagnostic{gid, code})
			page.Truncated = page.Truncated || strings.HasSuffix(code, "_budget")
		}
	}
	return page, verified, ""
}

func projectSteamEvent(e steamEventWire, gid string, appID uint32, locale string) (steamEvent, string) {
	a := e.Announcement
	// Old Store announcements use zero in both event slots. Their positive
	// announcement GID still identifies the article independently.
	if gid == "" || e.AppID != appID || e.ServerPassword != "" || a == nil || a.Event != gid ||
		!steamEventID(a.GID) || e.NewsPost != "" && e.NewsPost != "0" && e.NewsPost != a.GID {
		return steamEvent{}, "identity_invalid"
	}
	if a.Body == nil || strings.TrimSpace(*a.Body) == "" || strings.TrimSpace(a.Headline) == "" {
		return steamEvent{}, "body_missing"
	}
	if strings.ContainsRune(*a.Body, 0) || strings.ContainsRune(a.Headline, 0) || strings.ContainsRune(e.Name, 0) || strings.ContainsRune(a.URL, 0) {
		return steamEvent{}, "invalid_text"
	}
	if len(*a.Body) > steamEventsBodyBytes || len(a.Headline) > 2048 || len(e.Name) > 2048 || len(a.Tags) > 64 || len(a.URL) > 2048 ||
		slices.ContainsFunc(a.Tags, func(tag string) bool { return len(tag) > 128 || strings.ContainsRune(tag, 0) }) {
		return steamEvent{}, "field_budget"
	}
	for _, value := range []*int64{a.Post, a.Update, e.Start, e.End, e.Created, e.Modified} {
		if value != nil && (*value < 0 || *value > 4102444800) {
			return steamEvent{}, "invalid_time"
		}
	}
	for _, value := range []*int{e.Type, a.Language, a.Comments, a.VotesUp, a.VotesDown, e.Comments, e.VotesUp, e.VotesDown} {
		if value != nil && (*value < 0 || *value > 2147483647) {
			return steamEvent{}, "invalid_number"
		}
	}
	var published *bool
	switch string(e.Published) {
	case "1", "true":
		value := true
		published = &value
	case "0", "false":
		value := false
		published = &value
	}
	state := "unknown"
	if a.Language != nil {
		state = "different"
		if *a.Language == 0 && locale == "zh-cn" {
			state = "fallback"
		}
		if *a.Language == 0 && locale == "en" || *a.Language == 6 && locale == "zh-cn" {
			state = "declared_match"
		}
	}
	forum := a.Forum
	if !steamEventID(forum) {
		forum = e.Forum
	}
	if !steamEventID(forum) {
		forum = ""
	}
	clan := e.Clan
	if !steamEventID(clan) {
		clan = ""
	}
	item := steamEvent{
		EventGID: gid, AnnouncementGID: a.GID, ForumTopicID: forum, ClanID: clan, Type: e.Type, Name: e.Name,
		Headline: a.Headline, Body: *a.Body, CoverURL: steamPartnerCover(e.JSONData, a.ClanID, a.Language), OriginalURL: a.URL,
		Language: a.Language, LanguageState: state, Published: published, Hidden: flagged(e.Hidden) || flagged(e.Unlisted) || flagged(a.Hidden) || flagged(a.Banned),
		Tags: a.Tags, Comments: firstKnown(a.Comments, e.Comments), VotesUp: firstKnown(a.VotesUp, e.VotesUp), VotesDown: firstKnown(a.VotesDown, e.VotesDown),
		Post: a.Post, Update: a.Update, Start: e.Start, End: e.End, Created: e.Created, Modified: e.Modified,
	}
	item.URL = item.announcement(appID).AnnouncementURL()
	return item, ""
}

func steamPartnerCover(data, rawClan jsontext.Value, language *int) string {
	var clan string
	if len(rawClan) > 0 && rawClan[0] == '"' {
		if stdjson.Unmarshal(rawClan, &clan) != nil {
			return ""
		}
	} else {
		clan = string(rawClan)
	}
	lang := 0
	if language != nil {
		lang = *language
	}
	return storefront.PartnerEventCoverURL(clan, stdjson.RawMessage(data), lang)
}

func acquireSteamEvents(ctx context.Context, t SourceRequest, network egress.Client) Result {
	options, ok := steamEventsOptions(t.Params)
	app := steamAppID(t)
	if !ok || app == 0 {
		return Result{State: "failed", Code: "invalid_payload"}
	}
	sdk, err := newSteamClient(ctx, network, steamStorefrontBodyBytes)
	if err != nil {
		return steamFailed(t, "policy_denied", "events")
	}
	defer sdk.Close()
	raw, err := sdk.Web.Storefront.GetAdjacentPartnerEventsRaw(ctx, app, &options)
	if err != nil {
		return steamFailed(t, steamError(err), "events")
	}
	observedAt := time.Now().UTC()
	p, _ := Object[steamEventsParams](t.Params)
	page, verified, code := readSteamEventPage(raw, app, t.Scope.Locale, p.Limit())
	if code != "" {
		return steamFailed(t, code, "events")
	}
	if slices.ContainsFunc(page.Events, func(event steamEvent) bool {
		return event.AnnouncementGID != p.Anchor && event.Language != nil && *event.Language == 0 && event.Post != nil && *event.Post > 0
	}) {
		// Attribution is optional. Retain Events when Steam News is unavailable or its coverage differs.
		news, err := sdk.API.SteamNews.GetNewsForApp(ctx, app, p.news())
		if err == nil && news.AppNews.AppID == app {
			for i := range page.Events {
				event := &page.Events[i]
				if event.Post != nil && event.Language != nil && *event.Language == 0 {
					author := news.AppNews.AnnouncementAuthor(event.Headline, *event.Post)
					if len(author) <= 256 && !strings.ContainsRune(author, 0) {
						event.Author = author
					}
				}
			}
		}
	}
	state, reason := "present", ""
	if len(page.Events) == 0 {
		if page.Truncated {
			return steamFailed(t, "source_incomplete", "events")
		}
		if !verified && len(page.Diagnostics) != 0 {
			return steamFailed(t, "source_invalid", "events")
		}
		state, reason = "confirmed_empty", steamEventsEmpty
	}
	seg := resultSection(steamScope(t, "events"), state, reason, page, steamEventsDataBytes)
	seg.ObservedAt = observedAt
	return steamResult("", seg)
}

func normalizeSteamEvents(t SourceRequest, scope SectionScope, state string, raw jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	p, _ := Object[steamEventsParams](t.Params)
	limit := p.Limit()
	page, err := ResultObject[steamEventPage](raw)
	if err != nil || len(raw) > steamEventsDataBytes || page.AppID != steamAppID(t) || page.RequestedLocale != t.Scope.Locale ||
		len(page.Events) > limit || len(page.Diagnostics) > limit+1 ||
		page.Events == nil || state == "confirmed_empty" && (len(page.Events) != 0 || len(page.Diagnostics) != 0 || page.Truncated) ||
		state == "present" && len(page.Events) == 0 {
		return nil, nil, errors.New("invalid Store Events page")
	}
	seen := make(map[string]bool)
	for _, item := range page.Events {
		key := steamEventKey(item)
		if !validSteamNumericID(item.EventGID, true) || !steamEventID(item.AnnouncementGID) || seen[key] || len(item.Author) > 256 || strings.ContainsRune(item.Author, 0) ||
			len(item.Body) == 0 || len(item.Body) > steamEventsBodyBytes ||
			!item.announcement(page.AppID).MatchesAnnouncementURL(item.URL) {
			return nil, nil, errors.New("invalid Store Events article")
		}
		for _, count := range []*int{item.Language, item.Comments, item.VotesUp, item.VotesDown} {
			if count != nil && (*count < 0 || *count > 2147483647) {
				return nil, nil, errors.New("invalid Store Events number")
			}
		}
		seen[key] = true
	}
	data, err := json.Marshal(page)
	return data, data, err
}
