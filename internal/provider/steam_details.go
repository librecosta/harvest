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

	"github.com/gofurry/steam-go/web/storefront"

	"github.com/librecosta/harvest/internal/egress"
)

// The SDK's scalar fields do not preserve JSON presence. This projection
// covers only the facts for which null/absence differs from false or zero.
type steamStorePresence struct {
	Success bool `json:"success"`
	Data    struct {
		AppID       uint32          `json:"steam_appid"`
		IsFree      *bool           `json:"is_free"`
		RequiredAge jsontext.Value  `json:"required_age"`
		Platforms   *steamPlatforms `json:"platforms"`
		Release     *steamRelease   `json:"release_date"`
		Price       jsontext.Value  `json:"price_overview"`
	} `json:"data"`
}

type steamPlatforms struct {
	Windows *bool `json:"windows,omitempty"`
	Mac     *bool `json:"mac,omitempty"`
	Linux   *bool `json:"linux,omitempty"`
}

type steamRelease struct {
	ComingSoon *bool  `json:"coming_soon,omitempty"`
	Date       string `json:"date_text,omitempty"`
}

type steamAmounts struct {
	Currency string `json:"currency"`
	Initial  *int64 `json:"initial"`
	Final    *int64 `json:"final"`
	Discount *int   `json:"discount_percent"`
}

type steamLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type steamDescription struct {
	steamSource
	Name               string          `json:"name"`
	Type               string          `json:"type,omitempty"`
	Description        string          `json:"description,omitempty"`
	SupportedLanguages string          `json:"supported_languages,omitempty"`
	Developers         []string        `json:"developers,omitempty"`
	Publishers         []string        `json:"publishers,omitempty"`
	Platforms          *steamPlatforms `json:"platforms,omitempty"`
	Categories         []steamLabel    `json:"categories,omitempty"`
	Genres             []steamLabel    `json:"genres,omitempty"`
	Release            *steamRelease   `json:"release,omitempty"`
	Content            *steamContent   `json:"content_rating,omitempty"`
}

type steamContent struct {
	RequiredAge *int   `json:"required_age,omitempty"`
	ESRB        string `json:"esrb,omitempty"`
	PEGI        string `json:"pegi,omitempty"`
	Descriptors []int  `json:"descriptors,omitempty"`
}

func readSteamContent(d storefront.AppDetailsData, raw jsontext.Value) *steamContent {
	v := &steamContent{}
	var age storefront.FlexibleInt
	if len(raw) != 0 && string(raw) != "null" && string(raw) != `""` {
		if json.Unmarshal(raw, &age) != nil {
			return nil
		}
		n := age.Int()
		if n < 0 || n > 21 {
			return nil
		}
		v.RequiredAge = &n
	}
	if ratings, err := d.DecodeRatings(); err == nil {
		e := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(ratings["esrb"].Rating), " ", ""))
		switch e {
		case "E", "E10+", "T", "M", "AO":
			v.ESRB = e
		}
		p := strings.TrimSpace(ratings["pegi"].Rating)
		switch p {
		case "3", "7", "12", "16", "18":
			v.PEGI = p
		}
	}
	if d.ContentDescriptors != nil {
		if len(d.ContentDescriptors.IDs) > 16 {
			return nil
		}
		for _, id := range d.ContentDescriptors.IDs {
			if id <= 0 || id > 32767 {
				return nil
			}
			v.Descriptors = append(v.Descriptors, id)
		}
		slices.Sort(v.Descriptors)
		v.Descriptors = slices.Compact(v.Descriptors)
	}
	if v.RequiredAge == nil && v.ESRB == "" && v.PEGI == "" && len(v.Descriptors) == 0 {
		return nil
	}
	return v
}

func validSteamContent(v *steamContent) bool {
	if v == nil {
		return true
	}
	if v.RequiredAge != nil && (*v.RequiredAge < 0 || *v.RequiredAge > 21) ||
		!slices.Contains([]string{"", "E", "E10+", "T", "M", "AO"}, v.ESRB) ||
		!slices.Contains([]string{"", "3", "7", "12", "16", "18"}, v.PEGI) || len(v.Descriptors) > 16 {
		return false
	}
	prior := 0
	for _, id := range v.Descriptors {
		if id <= prior || id > 32767 {
			return false
		}
		prior = id
	}
	return v.RequiredAge != nil || v.ESRB != "" || v.PEGI != "" || len(v.Descriptors) != 0
}

type steamPrice struct {
	steamSource
	State   string        `json:"state"`
	Amounts *steamAmounts `json:"amounts,omitempty"`
}

func acquireSteamDetails(ctx context.Context, t SourceRequest, network egress.Client) Result {
	sections := []string{"details", "price", "media", "rich_details"}
	sdk, err := newSteamClient(ctx, network, steamStorefrontBodyBytes)
	if err != nil {
		return steamFailed(t, "policy_denied", sections...)
	}
	defer sdk.Close()
	p, _ := Object[steamDetailsParams](t.Params)
	options := &storefront.GetAppDetailsOptions{CountryCode: p.Country, Language: p.Language}
	appID := steamAppID(t)
	raw, err := sdk.Web.Storefront.GetAppDetailsRaw(ctx, appID, options)
	if err != nil {
		return steamFailed(t, steamError(err), sections...)
	}
	match, media, err := resolveSteamDetails(raw, appID)
	if err != nil {
		return steamFailed(t, steamError(err), sections...)
	}
	var presence map[string]steamStorePresence
	if err := json.Unmarshal(raw, &presence); err != nil {
		safe, cleanErr := omitMalformedRichFields(raw)
		if cleanErr != nil || json.Unmarshal(safe, &presence) != nil {
			return steamFailed(t, "source_invalid", sections...)
		}
	}
	strict := presence[match.ResponseKey]
	if !strict.Success || strict.Data.AppID != appID || match.RequestedAppID != appID || match.Result.Data.SteamAppID != appID || !match.Result.Success {
		return steamFailed(t, "source_invalid", sections...)
	}
	d, known := match.Result.Data, strict.Data
	source := steamProvenance(t)
	metadata := steamDescription{steamSource: source, Name: steamText(d.Name, 256), Type: steamText(d.Type, 48),
		Description: steamText(d.ShortDescription, 1536), SupportedLanguages: steamText(d.SupportedLanguages, 768),
		Developers: steamNames(d.Developers), Publishers: steamNames(d.Publishers), Platforms: known.Platforms, Release: known.Release,
		Content: readSteamContent(d, known.RequiredAge)}
	if metadata.Release != nil {
		metadata.Release.Date = steamText(d.ReleaseDate.Date, 128)
	}
	for _, row := range d.Categories {
		if row.ID > 0 {
			metadata.Categories = append(metadata.Categories, steamLabel{ID: strconv.Itoa(row.ID), Name: steamText(row.Description, 128)})
		}
	}
	for _, row := range d.Genres {
		if positiveSteamNumber(row.ID) {
			metadata.Genres = append(metadata.Genres, steamLabel{ID: row.ID, Name: steamText(row.Description, 128)})
		}
	}
	metadata.Categories = sortSteamLabels(metadata.Categories)
	metadata.Genres = sortSteamLabels(metadata.Genres)
	detail := steamSegment(t, "details", "source_invalid", nil)
	if metadata.Name != "" {
		detail = steamSegment(t, "details", "", metadata)
	}
	var amounts *steamAmounts
	badPrice := len(known.Price) != 0 && (json.Unmarshal(known.Price, &amounts) != nil || amounts != nil && !validSteamAmounts(amounts))
	price := steamSegment(t, "price", "price_unavailable", nil)
	switch {
	case badPrice:
		price = steamSegment(t, "price", "source_invalid", nil)
	case known.IsFree != nil && *known.IsFree && (amounts == nil || *amounts.Final == 0):
		price = steamSegment(t, "price", "", steamPrice{steamSource: source, State: "free"})
	case (known.IsFree == nil || !*known.IsFree) && amounts != nil:
		state := "priced"
		if *amounts.Final == 0 {
			state = "zero_price"
		}
		price = steamSegment(t, "price", "", steamPrice{steamSource: source, State: state, Amounts: amounts})
	case known.Release != nil && known.Release.ComingSoon != nil && *known.Release.ComingSoon:
		price = steamSegment(t, "price", "price_unreleased", nil)
	}
	return steamResult("", detail, price, steamMediaSegment(t, d, media), steamRichSegment(t, raw, match.ResponseKey))
}

func positiveSteamNumber(raw string) bool {
	v, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && v > 0 && strconv.FormatUint(v, 10) == raw
}

func steamNames(raw []string) []string {
	var values []string
	for _, s := range raw {
		if name := steamText(s, 128); name != "" {
			values = append(values, name)
		}
	}
	return sortedUnique(values)
}

func sortSteamLabels(rows []steamLabel) []steamLabel {
	slices.SortFunc(rows, func(a, b steamLabel) int {
		if a.ID != b.ID {
			return strings.Compare(a.ID, b.ID)
		}
		return strings.Compare(a.Name, b.Name)
	})
	return slices.CompactFunc(rows, func(a, b steamLabel) bool { return a.ID == b.ID })
}

func steamMediaURL(raw string) string {
	link := pageURL(nil, raw)
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Port() != "" || u.Path == "" || u.Path == "/" {
		return ""
	}
	host := u.Hostname()
	if strings.HasSuffix(host, ".steamstatic.com") || strings.HasSuffix(host, ".steamcontent.com") ||
		host == "steamcdn-a.akamaihd.net" || host == "steamuserimages-a.akamaihd.net" {
		return link
	}
	return ""
}

func validSteamAmounts(p *steamAmounts) bool {
	return p != nil && len(p.Currency) == 3 && strings.Trim(p.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" &&
		p.Initial != nil && p.Final != nil && p.Discount != nil && *p.Final >= 0 && *p.Initial >= *p.Final && *p.Discount >= 0 && *p.Discount <= 100
}

func normalizeSteamDetails(t SourceRequest, scope SectionScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	source := steamProvenance(t)
	switch scope.Kind {
	case "details":
		v, err := ResultObject[steamDescription](data)
		valid := err == nil && state == "present" && v.steamSource == source && v.Name != "" && validText(v.Name, 256) &&
			validText(v.Type, 48) && validText(v.Description, 1536) && validText(v.SupportedLanguages, 768) &&
			(v.Release == nil || validText(v.Release.Date, 128)) && slices.Equal(v.Developers, steamNames(v.Developers)) &&
			slices.Equal(v.Publishers, steamNames(v.Publishers)) && validSteamContent(v.Content)
		for _, rows := range [][]steamLabel{v.Categories, v.Genres} {
			valid = valid && slices.Equal(rows, sortSteamLabels(slices.Clone(rows)))
			for _, row := range rows {
				valid = valid && positiveSteamNumber(row.ID) && validText(row.Name, 128)
			}
		}
		return webData(valid, v, nil)
	case "rich_details":
		return normalizeSteamRichDetails(t, state, data)
	case "price":
		if t.Kind == "steam.price" && state == "confirmed_empty" {
			v, err := ResultObject[steamSource](data)
			return webData(err == nil && v == source, v, nil)
		}
		v, err := ResultObject[steamPrice](data)
		valid := err == nil && state == "present" && v.steamSource == source
		if t.Kind == "steam.price" {
			valid = valid && v.Amounts != nil && v.Amounts.Currency == SteamPriceCurrency(strings.ToUpper(t.Scope.Region))
		}
		if v.State == "free" {
			valid = valid && v.Amounts == nil
		} else {
			valid = valid && validSteamAmounts(v.Amounts) &&
				(v.State == "zero_price" && *v.Amounts.Final == 0 || v.State == "priced" && *v.Amounts.Final > 0)
		}
		return webData(valid, v, nil)
	case "media":
		return normalizeSteamMedia(source.AppID, state, data)
	default:
		return nil, nil, errors.New("unknown Steam details section")
	}
}

// Filtered AppDetails omits steam_appid. Only a single exact outer key
// identifies the requested game. Missing prices say nothing about ownership.
func acquireSteamPrice(ctx context.Context, t SourceRequest, network egress.Client) Result {
	sdk, err := newSteamClient(ctx, network, steamStorefrontBodyBytes)
	if err != nil {
		return steamFailed(t, "policy_denied", "price")
	}
	defer sdk.Close()
	p, _ := Object[steamDetailsParams](t.Params)
	raw, err := sdk.Web.Storefront.GetAppDetailsRaw(ctx, steamAppID(t), &storefront.GetAppDetailsOptions{
		CountryCode: p.Country, Language: p.Language, Filters: []string{"price_overview"}})
	if err != nil {
		return steamFailed(t, steamError(err), "price")
	}
	var rows map[string]struct {
		Success *bool          `json:"success"`
		Data    jsontext.Value `json:"data"`
	}
	if json.Unmarshal(raw, &rows) != nil || len(rows) != 1 {
		return steamFailed(t, "source_invalid", "price")
	}
	row, ok := rows[t.ExternalKey]
	if !ok || row.Success == nil {
		return steamFailed(t, "source_invalid", "price")
	}
	if !*row.Success {
		return steamFailed(t, "price_unavailable", "price")
	}
	var data struct {
		AppID *uint32        `json:"steam_appid"`
		Price jsontext.Value `json:"price_overview"`
	}
	switch row.Data.Kind() {
	case '[':
		var items []jsontext.Value
		if json.Unmarshal(row.Data, &items) != nil || len(items) != 0 {
			return steamFailed(t, "source_invalid", "price")
		}
	case '{':
		if json.Unmarshal(row.Data, &data) != nil || data.AppID != nil && *data.AppID != steamAppID(t) {
			return steamFailed(t, "source_invalid", "price")
		}
	default:
		return steamFailed(t, "source_invalid", "price")
	}
	if len(data.Price) == 0 {
		return steamResult("", resultSection(steamScope(t, "price"), "confirmed_empty", "price_unavailable", steamProvenance(t), steamSegmentBytes))
	}
	var quote struct {
		steamAmounts
		InitialFormatted string `json:"initial_formatted"`
		FinalFormatted   string `json:"final_formatted"`
	}
	if json.Unmarshal(data.Price, &quote) != nil || !validSteamAmounts(&quote.steamAmounts) || quote.Currency != SteamPriceCurrency(p.Country) {
		return steamFailed(t, "source_invalid", "price")
	}
	// Regional USD responses include the USD suffix. The US store also
	// reports currency=USD, but formats the same request with a bare dollar sign.
	if quote.Currency == "USD" && !strings.HasSuffix(quote.FinalFormatted, " USD") && !strings.HasSuffix(quote.InitialFormatted, " USD") {
		return steamFailed(t, "source_invalid", "price")
	}
	amounts := quote.steamAmounts
	state := "priced"
	if *amounts.Final == 0 {
		state = "zero_price"
	}
	return steamResult("", steamSegment(t, "price", "", steamPrice{steamSource: steamProvenance(t), State: state, Amounts: &amounts}))
}
