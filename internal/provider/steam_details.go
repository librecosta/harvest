package provider

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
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
		Price       *steamAmounts   `json:"price_overview"`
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

type steamMedia struct {
	steamSource
	Header      string   `json:"header,omitempty"`
	Capsule     string   `json:"capsule,omitempty"`
	Screenshots []string `json:"screenshots,omitempty"`
	Movies      []string `json:"movies,omitempty"`
}

func acquireSteamDetails(ctx context.Context, t Task, network egress.Client) Result {
	sections := []string{"details", "price", "media"}
	if t.Offer.OutputSchema == 3 {
		sections = append(sections, "rich_details")
	}
	var presence map[string]steamStorePresence
	transport := steamTransport{client: network, maxBytes: MaxSteamEvidenceBytes, store: &presence}
	if t.Offer.OutputSchema == 3 {
		transport.store = nil
	}
	var evidence SteamEvidence
	if t.CaptureSteamEvidence {
		transport.evidence = &evidence
	}
	sdk, err := newSteamClientWithOptions(transport)
	if err != nil {
		return steamFailed(t, "policy_denied", sections...)
	}
	defer sdk.Close()
	p, _ := Object[steamDetailsParams](t.Params)
	options := &storefront.GetAppDetailsOptions{CountryCode: p.Country, Language: p.Language}
	appID := steamAppID(t)
	var match storefront.AppDetailsMatch
	var mediaV2 steamMediaSourceV2
	var raw []byte
	if t.Offer.OutputSchema >= 2 {
		raw, err = sdk.Web.Storefront.GetAppDetailsRaw(ctx, appID, options)
		if err == nil {
			match, mediaV2, err = resolveSteamDetails(raw, appID, t.Offer.OutputSchema == 3)
		}
	} else {
		match, err = sdk.Web.Storefront.GetResolvedAppDetails(ctx, appID, options)
	}
	if err != nil {
		return steamFailed(t, steamError(err), sections...)
	}
	if t.Offer.OutputSchema == 3 {
		if err := json.Unmarshal(raw, &presence); err != nil {
			safe, cleanErr := omitMalformedRichFields(raw)
			if cleanErr != nil || json.Unmarshal(safe, &presence) != nil {
				return steamFailed(t, "source_invalid", sections...)
			}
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
	for _, row := range d.Categories[:min(len(d.Categories), 24)] {
		if row.ID > 0 {
			metadata.Categories = append(metadata.Categories, steamLabel{ID: strconv.Itoa(row.ID), Name: steamText(row.Description, 128)})
		}
	}
	for _, row := range d.Genres[:min(len(d.Genres), 24)] {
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
	price := steamSegment(t, "price", "price_unavailable", nil)
	switch {
	case known.IsFree != nil && *known.IsFree && (known.Price == nil || validSteamAmounts(known.Price) && *known.Price.Final == 0):
		price = steamSegment(t, "price", "", steamPrice{steamSource: source, State: "free"})
	case (known.IsFree == nil || !*known.IsFree) && validSteamAmounts(known.Price):
		state := "priced"
		if *known.Price.Final == 0 {
			state = "zero_price"
		}
		price = steamSegment(t, "price", "", steamPrice{steamSource: source, State: state, Amounts: known.Price})
	case known.Release != nil && known.Release.ComingSoon != nil && *known.Release.ComingSoon:
		price = steamSegment(t, "price", "price_unreleased", nil)
	}
	var assets Segment
	if t.Offer.OutputSchema >= 2 {
		assets = steamMediaSegmentV2(t, d, mediaV2)
	} else {
		assets = steamMediaSegmentV1(t, d, source)
	}
	segments := []Segment{detail, price, assets}
	if t.Offer.OutputSchema == 3 {
		segments = append(segments, steamRichSegment(t, raw, match.ResponseKey))
	}
	result := steamResult("", segments...)
	if len(evidence.Body) != 0 && metadata.Name != "" && (result.State == "succeeded" || result.State == "partial") {
		result.SteamEvidence = &evidence
	}
	return result
}

func steamMediaSegmentV1(t Task, d storefront.AppDetailsData, source steamSource) Segment {
	media := steamMedia{steamSource: source, Header: steamMediaURL(d.HeaderImage), Capsule: steamMediaURL(d.CapsuleImage)}
	if media.Capsule == "" {
		media.Capsule = steamMediaURL(d.CapsuleImageV5)
	}
	for _, screenshot := range d.Screenshots[:min(len(d.Screenshots), 8)] {
		link := steamMediaURL(screenshot.PathFull)
		if link == "" {
			link = steamMediaURL(screenshot.PathThumbnail)
		}
		if link != "" {
			media.Screenshots = append(media.Screenshots, link)
		}
	}
	for _, movie := range d.Movies[:min(len(d.Movies), 4)] {
		for _, candidate := range []string{movie.MP4.Max, movie.WebM.Max, movie.HLSH264, movie.DASHH264, movie.DASHAV1, movie.Thumbnail} {
			if link := steamMediaURL(candidate); link != "" {
				media.Movies = append(media.Movies, link)
				break
			}
		}
	}
	media.Screenshots, media.Movies = sortedUnique(media.Screenshots), sortedUnique(media.Movies)
	if media.hasLinks() {
		return steamSegment(t, "media", "", media)
	}
	return steamSegment(t, "media", "media_unavailable", nil)
}

func positiveSteamNumber(raw string) bool {
	v, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && v > 0 && strconv.FormatUint(v, 10) == raw
}

func steamNames(raw []string) []string {
	var values []string
	for _, s := range raw[:min(len(raw), 12)] {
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

func (v steamMedia) hasLinks() bool {
	return v.Header != "" || v.Capsule != "" || len(v.Screenshots) > 0 || len(v.Movies) > 0
}

func validSteamAmounts(p *steamAmounts) bool {
	return p != nil && len(p.Currency) == 3 && strings.Trim(p.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" &&
		p.Initial != nil && p.Final != nil && p.Discount != nil && *p.Final >= 0 && *p.Initial >= *p.Final && *p.Discount >= 0 && *p.Discount <= 100
}

func normalizeSteamDetails(t Task, scope SegmentScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	source := steamProvenance(t)
	switch scope.Dimensions["section"] {
	case "details":
		v, err := ObservationObject[steamDescription](data)
		valid := err == nil && state == "present" && v.steamSource == source && v.Name != "" && validText(v.Name, 256) &&
			validText(v.Type, 48) && validText(v.Description, 1536) && validText(v.SupportedLanguages, 768) &&
			(v.Release == nil || validText(v.Release.Date, 128)) && slices.Equal(v.Developers, steamNames(v.Developers)) &&
			slices.Equal(v.Publishers, steamNames(v.Publishers)) && validSteamContent(v.Content)
		for _, rows := range [][]steamLabel{v.Categories, v.Genres} {
			valid = valid && len(rows) <= 24 && slices.Equal(rows, sortSteamLabels(slices.Clone(rows)))
			for _, row := range rows {
				valid = valid && positiveSteamNumber(row.ID) && validText(row.Name, 128)
			}
		}
		return webData(valid, v, nil)
	case "rich_details":
		return normalizeSteamRichDetails(t, state, data)
	case "price":
		v, err := ObservationObject[steamPrice](data)
		valid := err == nil && state == "present" && v.steamSource == source
		if v.State == "free" {
			valid = valid && v.Amounts == nil
		} else {
			valid = valid && validSteamAmounts(v.Amounts) &&
				(v.State == "zero_price" && *v.Amounts.Final == 0 || v.State == "priced" && *v.Amounts.Final > 0)
		}
		return webData(valid, v, nil)
	default:
		if t.Offer.OutputSchema >= 2 {
			return normalizeSteamMediaV2(source.AppID, t.Offer.OutputSchema, state, data)
		}
		v, err := ObservationObject[steamMedia](data)
		valid := err == nil && state == "present" && v.steamSource == source && v.hasLinks() && v.Header == steamMediaURL(v.Header) &&
			v.Capsule == steamMediaURL(v.Capsule) && len(v.Screenshots) <= 8 && len(v.Movies) <= 4
		for _, rows := range [][]string{v.Screenshots, v.Movies} {
			valid = valid && slices.Equal(rows, sortedUnique(slices.Clone(rows)))
			for _, link := range rows {
				valid = valid && link != "" && steamMediaURL(link) == link
			}
		}
		return webData(valid, v, nil)
	}
}
