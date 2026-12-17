package provider

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"strings"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/provider/storelinks"
)

const SteamLinks = "steam.links"

type steamStoreLinks struct {
	steamSource
	Links []storelinks.Link `json:"links"`
}

// This page is shared by all languages and markets. prepare pins its exact path.
func steamLinksOperation(diagnostics []string) Operation {
	return Operation{Kind: SteamLinks, Class: SteamStorefront, NormalizeSource: steamApp,
		NormalizeParams: NormalizeObject[struct{}], Execute: acquireSteamLinks,
		Network: &egress.Source{Steam: true, AllowDirect: true, RequireRegion: true, Origins: []string{steamStore},
			FixedPath: "/app/", MaxRequests: 2, MaxBodyBytes: 2 << 20, ContentTypes: []string{"text/html"}},
		Policy: &ResultPolicy{Scopes: func(t SourceRequest) []SectionScope { return []SectionScope{steamScope(t, "store_links")} },
			MaxDataBytes: steamSegmentBytes, NormalizeScopedData: normalizeSteamLinks, DiagnosticEvidence: diagnostics}}
}

func acquireSteamLinks(ctx context.Context, t SourceRequest, network egress.Client) Result {
	source := steamProvenance(t)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL, nil)
	if err != nil {
		return steamFailed(t, "policy_denied", "store_links")
	}
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Accept-Language", "en")
	res, err := network.Do(req)
	if err != nil {
		return steamFailed(t, webNetworkCode(err), "store_links")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		code := webStatusCode(res.StatusCode)
		if res.StatusCode >= 300 && res.StatusCode < 400 {
			code = "source_redirect"
			if dest, err := res.Location(); err == nil && dest.Scheme == "https" && dest.Host == "store.steampowered.com" && dest.User == nil &&
				(strings.HasPrefix(dest.Path, "/agecheck/") || strings.HasPrefix(dest.Path, "/login/")) {
				code = "upstream_blocked"
			}
		}
		if code == "" {
			code = "steam_unavailable"
		}
		return steamFailed(t, code, "store_links")
	}
	links, err := storelinks.Parse(res.Body, t.ExternalKey)
	if err != nil {
		return steamFailed(t, "source_invalid", "store_links")
	}
	return steamResult("", steamSegment(t, "store_links", "", steamStoreLinks{source, links}))
}

func normalizeSteamLinks(t SourceRequest, _ SectionScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	v, err := ResultObject[steamStoreLinks](data)
	valid := err == nil && state == "present" && v.steamSource == steamProvenance(t) && v.Links != nil
	seen := map[string]bool{}
	for _, link := range v.Links {
		if strings.TrimSpace(link.Platform) == "" || len(link.Platform) > 100 || link.URL == "" || storelinks.Destination(link.URL) != link.URL || seen[link.URL] {
			valid = false
			break
		}
		seen[link.URL] = true
	}
	return webData(valid, v, nil)
}
