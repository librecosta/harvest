package provider

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"

	steam "github.com/gofurry/steam-go"
	"golang.org/x/net/html"

	"github.com/librecosta/harvest/internal/egress"
)

const (
	steamStorefrontBodyBytes = 512 << 10
	steamSegmentBytes        = 32 << 10
	steamStore               = "https://store.steampowered.com"
	steamAPI                 = "https://api.steampowered.com"
	steamDetailsPath         = "/api/appdetails"
	steamPlayersPath         = "/ISteamUserStats/GetNumberOfCurrentPlayers/v1/"
	steamPlayersLimit        = 4 << 10
)

type steamDetailsParams struct {
	Language string `json:"language"`
	Country  string `json:"store_country"`
}

type steamSource struct {
	AppID uint32 `json:"app_id"`
	Tier  string `json:"tier"`
	URL   string `json:"source_url"`
}

func steamOperations() []Operation {
	diagnostics := append(slices.Clone(webDiagnostics), "source_invalid", "source_incomplete", "source_redirect",
		"upstream_unavailable", "upstream_blocked", "steam_unavailable", "price_unavailable", "price_unreleased", "media_unavailable")
	storeNetwork := &egress.Source{Steam: true, AllowDirect: true, RequireRegion: true, Origins: []string{steamStore},
		FixedPath: steamDetailsPath, MaxRequests: 1, MaxBodyBytes: steamStorefrontBodyBytes,
		ContentTypes: []string{"application/json", "text/json", "text/javascript"}}
	return []Operation{
		steamLinksOperation(diagnostics),
		{Kind: "steam.price", Class: SteamStorefront, NormalizeSource: steamApp,
			NormalizeParams: normalizeSteamPriceParams, Execute: acquireSteamPrice, Network: storeNetwork,
			Policy: &ResultPolicy{Scopes: func(t SourceRequest) []SectionScope { return []SectionScope{steamScope(t, "price")} },
				MaxDataBytes: steamSegmentBytes, NormalizeScopedData: normalizeSteamDetails, EmptyEvidence: "price_unavailable", DiagnosticEvidence: diagnostics}},
		{
			Kind: "steam.details", Class: SteamStorefront, NormalizeSource: steamApp,
			NormalizeParams: normalizeSteamDetailsParams, Execute: acquireSteamDetails,
			Network: storeNetwork,
			Policy: &ResultPolicy{
				Scopes: func(t SourceRequest) []SectionScope {
					return []SectionScope{steamScope(t, "details"), steamScope(t, "price"), steamScope(t, "media"), steamScope(t, "rich_details")}
				},
				MaxDataBytes: steamSegmentBytes, NormalizeScopedData: normalizeSteamDetails, DiagnosticEvidence: diagnostics,
				ScopeBudget: func(s SectionScope) int {
					if s.Kind == "rich_details" {
						return steamRichDataBytes
					}
					return steamSegmentBytes
				},
			},
		},
		{
			Kind: "steam.players", Class: SteamWebAPI, NormalizeSource: steamApp,
			NormalizeParams: NormalizeObject[struct{}], Execute: acquireSteamPlayers,
			Network: &egress.Source{Steam: true, AllowDirect: true, RequireRegion: true, Origins: []string{steamAPI},
				FixedPath: steamPlayersPath, MaxRequests: 1, MaxBodyBytes: steamPlayersLimit,
				ContentTypes: []string{"application/json", "text/json", "text/javascript"}},
			Policy: &ResultPolicy{Scopes: func(t SourceRequest) []SectionScope { return []SectionScope{steamScope(t, "players")} },
				MaxDataBytes: steamSegmentBytes, NormalizeScopedData: normalizeSteamPlayers, DiagnosticEvidence: diagnostics},
		},
		steamAssetsOperation(), steamEventsOperation(),
	}
}

func steamLanguage(s string) string {
	switch strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "-")) {
	case "english", "en", "en-us":
		return "english"
	case "schinese", "zh-cn", "zh-hans":
		return "schinese"
	}
	return ""
}

// SteamPriceCurrency covers price-only work. CN and US use full AppDetails.
func SteamPriceCurrency(market string) string {
	switch market {
	case "HK":
		return "HKD"
	case "TW":
		return "TWD"
	case "JP":
		return "JPY"
	case "DE":
		return "EUR"
	case "BR":
		return "BRL"
	case "TR", "AR":
		return "USD"
	case "RU":
		return "RUB"
	}
	return ""
}

func normalizeSteamPriceParams(data jsontext.Value) (jsontext.Value, error) {
	v, err := Object[steamDetailsParams](data)
	v.Language, v.Country = steamLanguage(v.Language), strings.ToUpper(strings.TrimSpace(v.Country))
	if err != nil || v.Language != "schinese" || SteamPriceCurrency(v.Country) == "" {
		return nil, errors.New("unsupported Steam price conditions")
	}
	return json.Marshal(v)
}

func normalizeSteamDetailsParams(data jsontext.Value) (jsontext.Value, error) {
	v, err := Object[steamDetailsParams](data)
	v.Language, v.Country = steamLanguage(v.Language), strings.ToUpper(strings.TrimSpace(v.Country))
	if err != nil || v.Language == "" || !slices.Contains([]string{"CN", "US", "HK"}, v.Country) {
		return nil, errors.New("unsupported Steam language or store country")
	}
	return json.Marshal(v)
}

func NormalizeSteamScope(capability string, data jsontext.Value, scope Scope) (Scope, error) {
	scope.EgressRegion = strings.ToLower(scope.EgressRegion)
	if capability == SteamEvents {
		p, err := Object[steamEventsParams](data)
		if err != nil || steamLanguage(p.Language) != p.Language || p.Language == "" ||
			scope.Region != "" || scope.Locale != "" && steamLanguage(scope.Locale) != p.Language {
			return Scope{}, errors.New("Store Events scope conflicts with the requested language")
		}
		scope.Locale = "en"
		if p.Language == "schinese" {
			scope.Locale = "zh-cn"
		}
	} else if capability == "steam.price" || capability == "steam.details" || capability == SteamAssets {
		v, err := Object[steamDetailsParams](data)
		if err != nil || scope.Locale != "" && steamLanguage(scope.Locale) != v.Language ||
			scope.Region != "" && !strings.EqualFold(scope.Region, v.Country) {
			return Scope{}, errors.New("Steam scope conflicts with the requested language or store country")
		}
		scope.Locale, scope.Region = "en", strings.ToLower(v.Country)
		if v.Language == "schinese" {
			scope.Locale = "zh-cn"
		}
	} else if scope.Locale != "" || scope.Region != "" {
		return Scope{}, errors.New("Steam official API scopes only accept egress_region")
	}
	return scope, nil
}

// SteamRequestURI ties transport to the SDK operation for this source.
func SteamRequestURI(capability, app string, params jsontext.Value) string {
	if normalized, err := steamApp(app); err != nil || normalized != app {
		return ""
	}
	query := url.Values{"appid": {app}}
	switch capability {
	case SteamLinks:
		return "/app/" + app + "/"
	case SteamAssets:
		return steamAssetsURI(app, params)
	case SteamEvents:
		return steamEventsURI(app, params)
	case "steam.details", "steam.price":
		p, err := Object[steamDetailsParams](params)
		if err != nil || steamLanguage(p.Language) != p.Language || p.Language == "" {
			return ""
		}
		query = url.Values{"appids": {app}, "cc": {p.Country}, "l": {p.Language}}
		if capability == "steam.price" {
			if SteamPriceCurrency(p.Country) == "" || p.Language != "schinese" {
				return ""
			}
			query.Set("filters", "price_overview")
		} else if !slices.Contains([]string{"CN", "US", "HK"}, p.Country) {
			return ""
		}
		return steamDetailsPath + "?" + query.Encode()
	case "steam.players":
		return steamPlayersPath + "?" + query.Encode()
	}
	return ""
}

func steamAppID(t SourceRequest) uint32 {
	id, _ := strconv.ParseUint(t.ExternalKey, 10, 32)
	return uint32(id)
}

func steamProvenance(t SourceRequest) steamSource {
	switch t.Kind {
	case SteamLinks:
		return steamSource{steamAppID(t), "observed_storefront", steamStore + SteamRequestURI(t.Kind, t.ExternalKey, t.Params)}
	case "steam.details", "steam.price":
		return steamSource{steamAppID(t), "observed_storefront", steamStore + steamDetailsPath}
	default:
		return steamSource{steamAppID(t), "official_api", steamAPI + steamPlayersPath}
	}
}

func steamScope(t SourceRequest, section string) SectionScope {
	return SectionScope{Kind: section}
}

func steamSegment(t SourceRequest, section, code string, data any) Section {
	state, evidence := "present", ""
	if data == nil {
		state, evidence = "unavailable", code
		if code == "source_invalid" || code == "source_incomplete" {
			state = "invalid"
		}
	} else if code == "empty_page" {
		state, evidence = "confirmed_empty", code
	}
	limit := steamSegmentBytes
	if section == "rich_details" {
		limit = steamRichDataBytes
	}
	return resultSection(steamScope(t, section), state, evidence, data, limit)
}

func steamResult(code string, segments ...Section) Result {
	scopes := make([]SectionScope, len(segments))
	for i := range segments {
		scopes[i] = SectionScope{Kind: segments[i].Kind, Dimensions: segments[i].Dimensions}
	}
	result := webResult(scopes, code, segments...)
	if result.State == "succeeded" && slices.ContainsFunc(segments, SteamSectionPartial) {
		result.State, result.Code = "partial", "incomplete"
	}
	return result
}

// SteamSectionPartial identifies usable Steam evidence with incomplete coverage.
func SteamSectionPartial(s Section) bool {
	if s.State != "present" {
		return false
	}
	switch s.Kind {
	case "assets":
		value, _ := ResultObject[steamAssetSet](s.Data)
		return value.Truncated
	case "media":
		value, _ := ResultObject[steamMediaV2](s.Data)
		return value.Truncated != nil && *value.Truncated
	case "rich_details":
		value, _ := ResultObject[steamRichDetails](s.Data)
		return len(value.Truncated) != 0 || len(value.Invalid) != 0
	case "events":
		value, _ := ResultObject[steamEventPage](s.Data)
		return value.Truncated || len(value.Diagnostics) != 0
	default:
		return false
	}
}

func steamFailed(t SourceRequest, code string, sections ...string) Result {
	segments := make([]Section, 0, len(sections))
	for _, section := range sections {
		segments = append(segments, steamSegment(t, section, code, nil))
	}
	return steamResult(code, segments...)
}

var errSteamJSON = errors.New("invalid Steam response JSON")

func steamError(err error) string {
	switch {
	case errors.Is(err, egress.ErrUpstreamBlocked):
		return "upstream_blocked"
	case errors.Is(err, egress.ErrBudget):
		return "source_incomplete"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, egress.ErrBodyInterrupted):
		return webNetworkCode(err)
	case errors.Is(err, errSteamJSON), errors.Is(err, egress.ErrResponse):
		return "source_invalid"
	}
	var api *steam.APIError
	if errors.As(err, &api) {
		if code := webStatusCode(api.StatusCode); code != "" {
			return code
		}
		switch {
		case api.StatusCode >= 400:
			return "http_error"
		case api.StatusCode >= 300 && api.StatusCode < 400:
			return "source_redirect"
		case api.Kind == steam.ErrorKindDecode:
			return "source_invalid"
		case api.Kind == steam.ErrorKindAPIResponse:
			return "steam_unavailable"
		case api.Kind == steam.ErrorKindRequestBuild:
			return "policy_denied"
		}
	}
	return webNetworkCode(err)
}

// Steam uses HTML in text fields. Retain visible text and discard markup,
// script/style contents and attributes, including URLs in those attributes.
func steamText(raw string, limit int) string {
	if !strings.Contains(raw, "<") {
		return cleanText(raw, limit)
	}
	z := html.NewTokenizer(strings.NewReader(raw))
	z.SetMaxBuf(64 << 10)
	var text strings.Builder
	hidden := false
	for text.Len() < 2*limit {
		switch z.Next() {
		case html.ErrorToken:
			return cleanText(text.String(), limit)
		case html.StartTagToken:
			tag, _ := z.TagName()
			hidden = hidden || string(tag) == "script" || string(tag) == "style"
		case html.EndTagToken:
			tag, _ := z.TagName()
			if string(tag) == "script" || string(tag) == "style" {
				hidden = false
			}
		case html.TextToken:
			if !hidden {
				text.Write(z.Text())
				text.WriteByte(' ')
			}
		}
	}
	return cleanText(text.String(), limit)
}

func decodeSteamNumericID(raw jsontext.Value, zero bool) string {
	id := string(raw)
	if len(id) >= 2 && id[0] == '"' {
		var decoded string
		if json.Unmarshal(raw, &decoded) != nil {
			return ""
		}
		id = decoded
	}
	if validSteamNumericID(id, zero) {
		return id
	}
	return ""
}

func validSteamNumericID(id string, zero bool) bool {
	return zero && id == "0" || positiveSteamNumber(id)
}
