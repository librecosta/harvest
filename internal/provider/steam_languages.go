package provider

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"

	"github.com/gofurry/steam-go/api/storebrowseservice"
	"github.com/gofurry/steam-go/web/storefront"
)

type steamLanguages struct {
	AppID  uint32                                 `json:"app_id"`
	Source string                                 `json:"source_surface"`
	Items  []storebrowseservice.SupportedLanguage `json:"items"`
}

// Only a complete table can replace previous support. Keep Valve's order for
// display, but ignore row order and request locale when comparing content.
func (v steamLanguages) support() (map[string]storebrowseservice.SupportedLanguage, string) {
	if len(v.Items) == 0 {
		return nil, "source_incomplete"
	}
	if len(v.Items) > 128 {
		return nil, "source_invalid"
	}
	rows := make(map[string]storebrowseservice.SupportedLanguage, len(v.Items))
	for _, item := range v.Items {
		language, ok := storefront.StoreBrowseLanguage(item)
		if _, duplicate := rows[language.SteamName]; !ok || duplicate {
			return nil, "source_invalid"
		}
		if item.Supported == nil || item.Subtitles == nil || item.FullAudio == nil {
			return nil, "source_incomplete"
		}
		rows[language.SteamName] = item
	}
	return rows, ""
}

func browseLanguages(t SourceRequest, raw jsontext.Value, at time.Time) Section {
	v := steamLanguages{AppID: steamAppID(t), Source: steamBrowseSurface}
	if len(raw) > 0 && json.Unmarshal(raw, &v.Items) != nil {
		return steamSegment(t, "languages", "source_invalid", nil)
	}
	if _, code := v.support(); code != "" {
		return steamSegment(t, "languages", code, nil)
	}
	s := steamSegment(t, "languages", "", v)
	s.ObservedAt = at
	return s
}

func normalizeSteamBrowse(t SourceRequest, scope SectionScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	if scope.Kind == "assets" {
		return normalizeSteamAssets(t, scope, state, data)
	}
	v, err := ResultObject[steamLanguages](data)
	rows, code := v.support()
	return webData(scope.Kind == "languages" && state == "present" && err == nil && code == "" && v.AppID == steamAppID(t) && v.Source == steamBrowseSurface, v, rows)
}
