package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/librecosta/harvest/internal/egress"
)

const (
	webBodyLimit = 512 << 10
	dnsBodyLimit = 16 << 10
	resolverID   = "google-public-dns"
	resolverPath = "/dns-query"
)

var webDiagnostics = []string{
	"policy_denied", "proxy_unavailable", "transport_error", "timeout", "network_quota_deferred", "network_budget_exhausted",
	"tls_name_mismatch", "tls_expired", "tls_untrusted", "tls_verification_failed",
	"body_incomplete", "html_invalid", "unsupported_encoding",
	"body_limit", "body_timeout", "body_interrupted", "non_html", "html_prefix", "redirect_not_followed", "http_no_content", "upstream_unauthorized", "upstream_forbidden",
	"source_missing", "upstream_unavailable", "http_error",
	"resolver_unavailable", "resolver_servfail", "resolver_refused", "dns_invalid",
	"upstream_throttled", "robots_blocked", "robots_unavailable",
}

func webOperations() []Operation {
	return []Operation{
		{
			Kind: "web.http", Class: WebHTTP, NormalizeSource: origin,
			NormalizeParams: NormalizeObject[struct{}], Execute: acquireHTTP,
			Network: &egress.Source{WebMethod: http.MethodGet, CanonicalWebRedirect: true, RespectRobots: true, AllowDirect: true, RequireRegion: true,
				MaxRequests: 3 * (1 + egress.MaxWebRedirects), MaxBodyBytes: webBodyLimit, ContentTypes: []string{"text/html", "application/xhtml+xml"}},
			Policy: webPolicy(httpScopes, ""),
		},
		{
			Kind: "web.tls", Class: WebHTTP, NormalizeSource: origin,
			NormalizeParams: NormalizeObject[struct{}], Execute: acquireTLS,
			Network: &egress.Source{WebMethod: http.MethodHead, AllowDirect: true, RequireRegion: true,
				MaxRequests: 1, MaxBodyBytes: 1024, ContentTypes: []string{"text/html"}},
			Policy: webPolicy(func(t SourceRequest) []SectionScope { return []SectionScope{webScope(t, "tls")} }, ""),
		},
		{
			Kind: "web.dns", Class: DNSResolver, NormalizeSource: domain,
			NormalizeParams: normalizeDNSParams, Execute: acquireDNS,
			Network: &egress.Source{Origins: []string{"https://dns.google"}, FixedPath: resolverPath,
				AllowDirect: true, RequireRegion: true, MaxRequests: 8, MaxBodyBytes: dnsBodyLimit,
				ContentTypes: []string{"application/dns-message"}},
			Policy: webPolicy(dnsScopes, "dns_response"),
		},
		{
			Kind: "web.rdap", Class: RDAP, NormalizeSource: egress.RegistrableDomain,
			NormalizeParams: NormalizeObject[struct{}], Execute: acquireRDAP,
			Network: &egress.Source{AllowDirect: true, RequireRegion: true, RDAP: true,
				MaxRequests: 2, MaxBodyBytes: egress.RDAPMaxBytes, ContentTypes: []string{"application/octet-stream"}},
			Policy: &ResultPolicy{Scopes: func(t SourceRequest) []SectionScope { return []SectionScope{webScope(t, "rdap")} },
				MaxDataBytes: 32 << 10, DiagnosticEvidence: append(slices.Clone(webDiagnostics), discoveryDiagnostics...),
				NormalizeScopedData: func(t SourceRequest, _ SectionScope, state string, data jsontext.Value) (jsontext.Value, jsontext.Value, error) {
					return normalizeRDAP(t, state, data)
				}, NormalizeDiagnosticData: normalizeDiscoveryDiagnostic},
		},
	}
}

func webPolicy(scopes func(SourceRequest) []SectionScope, empty string) *ResultPolicy {
	return &ResultPolicy{
		Scopes: scopes, MaxDataBytes: 32 << 10, EmptyEvidence: empty,
		DiagnosticEvidence: webDiagnostics, NormalizeScopedData: normalizeWebData,
	}
}

func webScope(t SourceRequest, kind string) SectionScope {
	return SectionScope{Kind: kind}
}

func httpScopes(t SourceRequest) []SectionScope {
	return []SectionScope{webScope(t, "http"), webScope(t, "html")}
}

// WebHTTPTLSScope is additional evidence from a verified HTTPS response.
// A normal HTTP result has no obligation to include it.
func WebHTTPTLSScope(t SourceRequest) (SectionScope, bool) {
	return webScope(t, "tls"), strings.HasPrefix(t.ExternalKey, "https://")
}

func webSegment(scope SectionScope, state, evidence string, data any) Section {
	return resultSection(scope, state, evidence, data, 32<<10)
}

func resultSection(scope SectionScope, state, evidence string, data any, limit int) Section {
	seg := Section{Kind: scope.Kind, Dimensions: scope.Dimensions, State: state, Evidence: evidence, ObservedAt: time.Now().UTC()}
	if data != nil {
		value, err := json.Marshal(data, json.Deterministic(true))
		if err != nil || len(value) > limit {
			seg.State, seg.Evidence = "invalid", "html_invalid"
		} else {
			seg.Data = value
		}
	}
	return seg
}

func webResult(scopes []SectionScope, code string, segments ...Section) Result {
	if len(segments) == 0 {
		for _, scope := range scopes {
			segments = append(segments, webSegment(scope, "unavailable", code, nil))
		}
	}
	valid := 0
	for _, seg := range segments {
		if seg.State == "present" || seg.State == "confirmed_empty" {
			valid++
		}
	}
	state := "partial"
	switch valid {
	case len(scopes):
		state, code = "succeeded", ""
	case 0:
		state = "failed"
	}
	if state != "succeeded" && code == "" {
		code = "incomplete"
	}
	return Result{State: state, Code: code, Sections: segments}
}

func webNetworkCode(err error) string {
	for _, known := range []error{egress.ErrBodyInterrupted, egress.ErrUpstreamUnavailable, egress.ErrRobotsBlocked, egress.ErrRobotsUnknown, egress.ErrUpstreamUnauthorized, egress.ErrUpstreamForbidden, egress.ErrUpstreamThrottled, egress.ErrTLSName, egress.ErrTLSExpired, egress.ErrTLSUntrusted, egress.ErrTLSVerify, egress.ErrProxy} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	case errors.Is(err, egress.ErrPolicy):
		return "policy_denied"
	case errors.Is(err, egress.ErrDeferred):
		return "network_quota_deferred"
	case errors.Is(err, egress.ErrBudget):
		return "network_budget_exhausted"
	default:
		return "transport_error"
	}
}

func hashWeb(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func webDigest(s string) bool {
	digest, err := hex.DecodeString(s)
	return err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == s
}

func cleanText(value string, limit int) string {
	var out strings.Builder
	var space bool
	for _, r := range value {
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if out.Len()+len(string(r))+1 > limit {
			break
		}
		if space {
			out.WriteByte(' ')
			space = false
		}
		out.WriteRune(r)
	}
	return out.String()
}

func normalizeWebData(task SourceRequest, scope SectionScope, state string, value jsontext.Value) (jsontext.Value, jsontext.Value, error) {
	switch scope.Kind {
	case "http":
		return normalizeHTTP(task, state, value)
	case "html":
		return normalizeHTML(task, state, value)
	case "tls":
		return normalizeTLS(task, state, value)
	case "dns":
		return normalizeDNS(task, scope, state, value)
	default:
		return nil, nil, errors.New("unknown Web observation section")
	}
}

func webData[T any](valid bool, data T, semantic any) (jsontext.Value, jsontext.Value, error) {
	if !valid {
		return nil, nil, errors.New("invalid Web observation")
	}
	encoded, err := json.Marshal(data, json.Deterministic(true))
	if semantic == nil || err != nil {
		return encoded, encoded, err
	}
	projected, err := json.Marshal(semantic, json.Deterministic(true))
	return encoded, projected, err
}

func validText(value string, n int) bool {
	return cleanText(value, n) == value
}

func webStatusCode(status int) string {
	if egress.TemporaryStatus(status) {
		return "upstream_unavailable"
	}
	switch status {
	case http.StatusTooManyRequests:
		return "upstream_throttled"
	case http.StatusUnauthorized:
		return "upstream_unauthorized"
	case http.StatusForbidden:
		return "upstream_forbidden"
	}
	return ""
}

func validVantage(kind string) bool {
	return kind == "" || kind == egress.Direct || egress.ProxyKind(kind)
}

func sortedUnique(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}
