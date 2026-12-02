package provider

import (
	"encoding/json/jsontext"
	"errors"
	"mime"
	"net/http"
	"net/url"

	"github.com/librecosta/harvest/internal/egress"
)

const (
	robotsLimit   = 512 << 10
	sitemapLimit  = 512 << 10
	assetLimit    = 128 << 10
	manifestLimit = 32 << 10
)

var discoveryDiagnostics = []string{
	"robots_unavailable", "robots_blocked", "candidate_unavailable", "rdap_bootstrap_unavailable", "rdap_registry_missing",
	"source_missing", "source_redirect", "source_invalid", "source_incomplete", "upstream_unavailable",
}

func discoveryResult(scope SectionScope, code string, data any) Result {
	scopes := []SectionScope{scope}
	if data == nil {
		state := "unavailable"
		if code == "source_invalid" || code == "source_incomplete" {
			state = "invalid"
		}
		return webResult(scopes, code, webSegment(scope, state, code, nil))
	}
	return webResult(scopes, "", webSegment(scope, "present", "", data))
}

func discoveryNetworkCode(err error) string {
	for _, known := range []error{egress.ErrRobotsUnknown, egress.ErrRobotsBlocked, egress.ErrCandidate,
		egress.ErrBootstrapUnavailable, egress.ErrRegistryMissing} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return webNetworkCode(err)
}

func discoveryStatus(status int) string {
	if code := webStatusCode(status); code != "" {
		return code
	}
	switch {
	case status == http.StatusOK:
		return ""
	case status == http.StatusNotFound || status == http.StatusGone:
		return "source_missing"
	case status >= 300 && status < 400:
		return "source_redirect"
	case status >= 500:
		return "upstream_unavailable"
	default:
		return "source_invalid"
	}
}

type redirectHint struct {
	URL      string `json:"url"`
	Verified bool   `json:"verified"`
}

func discoveryFailure(scope SectionScope, res *http.Response, code string) Result {
	if code == "source_redirect" {
		if target, err := res.Location(); err == nil {
			if link := pageURL(nil, target.String()); link != "" {
				return webResult([]SectionScope{scope}, code, webSegment(scope, "unavailable", code, redirectHint{URL: link}))
			}
		}
	}
	return discoveryResult(scope, code, nil)
}

func normalizeDiscoveryDiagnostic(code string, data jsontext.Value) (jsontext.Value, error) {
	v, err := ResultObject[redirectHint](data)
	if err != nil || code != "source_redirect" || v.Verified || v.URL == "" || v.URL != pageURL(nil, v.URL) {
		return nil, errors.New("invalid unresolved redirect")
	}
	clean, _, err := webData(true, v, nil)
	return clean, err
}

func discoveryBody(res *http.Response, limit int64, gzipFile bool) ([]byte, string) {
	body, err := egress.ReadBounded(res, limit, gzipFile)
	switch {
	case errors.Is(err, egress.ErrBudget):
		return nil, "source_incomplete"
	case errors.Is(err, egress.ErrResponse):
		return nil, "source_invalid"
	case err != nil:
		return nil, webNetworkCode(err)
	}
	return body, ""
}

func mediaType(res *http.Response) string {
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	return media
}

func finalURL(res *http.Response) *url.URL {
	if res.Request == nil {
		return nil
	}
	return res.Request.URL
}
