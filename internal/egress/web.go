package egress

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

const MaxWebRedirects = 3

var (
	ErrTLSName              = errors.New("tls_name_mismatch")
	ErrTLSExpired           = errors.New("tls_expired")
	ErrTLSUntrusted         = errors.New("tls_untrusted")
	ErrTLSVerify            = errors.New("tls_verification_failed")
	ErrProxy                = errors.New("proxy_unavailable")
	ErrBodyInterrupted      = errors.New("body_interrupted")
	ErrUpstreamUnavailable  = errors.New("upstream_unavailable")
	ErrResponse             = errors.New("invalid_source_response")
	ErrUpstreamUnauthorized = errors.New("upstream_unauthorized")
	ErrUpstreamForbidden    = errors.New("upstream_forbidden")
	ErrUpstreamThrottled    = errors.New("upstream_throttled")
	ErrUpstreamBlocked      = errors.New("upstream_blocked")
)

// WebTarget permits the canonical Target's standard HTTP(S) endpoint only.
// A literal IP is checked here as well as at the connect boundary.
func (s Source) WebTarget(key string) bool {
	u, err := url.Parse(key)
	return err == nil && s.WebMethod != "" && u.Path == "" && u.RawQuery == "" &&
		!u.ForceQuery && key == u.Scheme+"://"+u.Host && s.webURL(u, key)
}

func (s Source) webURL(u *url.URL, destination string) bool {
	if u == nil || u.Opaque != "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || s.WebMethod == http.MethodHead)) ||
		u.Scheme+"://"+u.Host != destination || !ValidHostPort(u) || u.Port() != "" {
		return false
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
		return allowedIP(ip, false)
	}
	return strings.Contains(u.Hostname(), ".")
}

func WebRequestURI(uri string) bool {
	if len(uri) > 2048 || !strings.HasPrefix(uri, "/") || strings.ContainsAny(uri, "#\\") {
		return false
	}
	u, err := url.ParseRequestURI(uri)
	return err == nil && u.RequestURI() == uri && !strings.HasPrefix(u.Path, "//") &&
		!strings.ContainsAny(u.Path, "\\\x00\r\n")
}

func redirectStatus(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// webDo follows only responses produced by this session. Using RoundTrip
// directly also preserves valid response/TLS evidence on malformed Location.
func (s *Session) webDo(r *http.Request) (*http.Response, error) {
	for hop := 0; ; hop++ {
		res, err := s.RoundTrip(r)
		if err != nil {
			if prior := r.Response; s.source.CanonicalWebRedirect && prior != nil {
				prior.Request = prior.Request.WithContext(context.WithValue(prior.Request.Context(), redirectErrorKey{}, safeError(err)))
				return prior, nil
			}
			return nil, safeError(err)
		}
		if hop >= MaxWebRedirects || !redirectStatus(res.StatusCode) {
			return res, nil
		}
		next, err := res.Location()
		if err != nil || !s.webRedirect(r.URL, next) {
			return res, nil
		}
		_ = res.Body.Close()
		follow := r.Clone(r.Context())
		follow.URL, follow.Host, follow.Response = next, "", res
		if r.URL.Scheme != next.Scheme || r.URL.Host != next.Host {
			for key := range follow.Header {
				switch strings.ToLower(key) {
				case "accept", "accept-language", "user-agent":
				default:
					follow.Header.Del(key)
				}
			}
		}
		r = follow
	}
}

type redirectErrorKey struct{}

// ResponseRedirectError reports why a verified redirect could not be completed,
// while letting the provider retain the HTTP response from the previous hop.
func ResponseRedirectError(response *http.Response) error {
	if response == nil || response.Request == nil {
		return nil
	}
	err, _ := response.Request.Context().Value(redirectErrorKey{}).(error)
	return err
}

func (s Source) InitialPath() string {
	if s.WebPath == "" {
		return "/"
	}
	return s.WebPath
}

func (s *Session) redirectFrom(previous *http.Response, next *url.URL) bool {
	if responseRoute(previous).session != s || !redirectStatus(previous.StatusCode) {
		return false
	}
	location, err := previous.Location()
	return err == nil && location.String() == next.String() && s.webRedirect(previous.Request.URL, next)
}

func (s *Session) webRedirect(from, u *url.URL) bool {
	if u == nil {
		return false
	}
	origin := s.target.Origin
	if s.source.CanonicalWebRedirect {
		if !WebCanonicalHop(from, u) {
			return false
		}
		origin = u.Scheme + "://" + u.Host
	}
	return s.source.WebMethod == http.MethodGet && s.source.webURL(u, origin) &&
		WebRequestURI(u.RequestURI()) && (s.source.WebPath == "" || DiscoveryPath(u.RequestURI()))
}

// WebCanonicalHop limits origin changes to an HTTPS upgrade or an exact www
// alias. Each resulting connection still validates all resolved addresses.
func WebCanonicalHop(from, to *url.URL) bool {
	if from == nil || to == nil || to.Port() != "" || to.User != nil || to.Opaque != "" ||
		(to.Scheme != from.Scheme && !(from.Scheme == "http" && to.Scheme == "https")) ||
		(to.Scheme != "https" && to.Scheme != "http") || !ValidHostPort(to) {
		return false
	}
	a, b := from.Hostname(), to.Hostname()
	return a == b || strings.TrimPrefix(a, "www.") == strings.TrimPrefix(b, "www.")
}
