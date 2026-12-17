package egress

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/jsontext"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Client is the only network service given to a compiled Provider.
type Client interface {
	Do(*http.Request) (*http.Response, error)
}

type Request struct {
	PathID    string
	Method    string
	RDAPStage int16
}

type Admission struct {
	Endpoint string
	Complete func(Usage)
}

type Admit func(context.Context, Request) (Admission, error)

type Usage struct {
	HTTPStatus int    `json:"-"`
	Outcome    string `json:"outcome"`
	Bytes      int64  `json:"bytes"`

	ThrottleSeconds int32         `json:"throttle_seconds,omitempty"`
	RetryAfter      time.Duration `json:"-"`
	FailureStage    string        `json:"-"`

	Bootstrap jsontext.Value `json:"bootstrap,omitzero"`
}

type Session struct {
	pool      *Pool
	ctx       context.Context
	cancel    context.CancelFunc
	plan      Plan
	source    Source
	operation string
	admit     Admit
	timeout   time.Duration
	sent      int32
	target    WebDestination
	client    http.Client
	mu        sync.Mutex

	calls  sync.WaitGroup
	closed bool
}

type WebDestination struct {
	Origin string

	SteamURI           string
	SteamSupplementURI string
}

type responseContextKey struct{}
type responseContext struct {
	session *Session
	path    Path
}

func ResponsePath(response *http.Response) Path {
	return responseRoute(response).path
}

func responseRoute(response *http.Response) responseContext {
	if response != nil && response.Request != nil {
		path, _ := response.Request.Context().Value(responseContextKey{}).(responseContext)
		return path
	}
	return responseContext{}
}

func (p *Pool) Session(ctx context.Context, plan Plan, source Source, operation string, timeout time.Duration, admit Admit, target WebDestination) *Session {
	ctx, cancel := context.WithCancel(ctx)
	s := &Session{pool: p, ctx: ctx, cancel: cancel, plan: plan, source: source, operation: operation, timeout: timeout, admit: admit, target: target}
	s.client = http.Client{
		Transport: s,
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) == 1 && s.steamPageRedirect(r) {
				r.Header.Del("Referer")
				return nil
			}
			if s.source.FixedPath != "" {
				return http.ErrUseLastResponse
			}
			if len(via) >= 4 || s.source.Origin(r.URL) < 0 ||
				(via[len(via)-1].URL.Scheme == "https" && r.URL.Scheme != "https") {
				return ErrPolicy
			}
			if s.source.Origin(r.URL) != s.source.Origin(via[0].URL) || s.source.Origin(r.URL) != s.source.Origin(via[len(via)-1].URL) {
				// Go forwards some sensitive headers to subdomains by default.
				// Use an allowlist across any change of scheme or authority.
				for k := range r.Header {
					if !strings.EqualFold(k, "Accept") && !strings.EqualFold(k, "User-Agent") {
						delete(r.Header, k)
					}
				}
			}
			return nil
		},
	}
	return s
}

type scopedClient struct{ session *Session }

func (s *Session) Client() Client { return scopedClient{s} }

func (c scopedClient) Do(r *http.Request) (*http.Response, error) {
	if r == nil || r.URL == nil {
		return nil, ErrPolicy
	}
	s := c.session
	if s.source.RDAP {
		return nil, ErrPolicy
	}
	if s.source.WebMethod != "" {
		if !s.source.WebTarget(s.target.Origin) || !s.source.webURL(r.URL, s.target.Origin) ||
			r.Method != s.source.WebMethod || r.URL.RequestURI() != s.source.InitialPath() || r.Response != nil {
			return nil, ErrPolicy
		}
		return s.webDo(r)
	}
	res, err := s.client.Do(r)
	if err == nil {
		return res, nil
	}
	return nil, safeError(err)
}

func safeError(err error) error {
	for _, safe := range []error{ErrPolicy, ErrBudget, ErrDeferred, ErrUnavailable, ErrResponse, ErrBodyInterrupted, ErrUpstreamUnavailable, ErrUpstreamBlocked, ErrUpstreamUnauthorized, ErrUpstreamForbidden, ErrUpstreamThrottled, ErrRobotsUnknown, ErrRobotsBlocked, ErrCandidate, ErrBootstrapRequired, ErrBootstrapReady, ErrBootstrapUnavailable, ErrRegistryMissing, ErrTLSName, ErrTLSExpired, ErrTLSUntrusted, ErrTLSVerify, ErrProxy, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return ErrUnavailable
}

func (s *Session) Close() {
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.calls.Wait()
}

// Permit one canonical app slug from this session's original response.
// The redirected GET goes through normal per-request admission and settlement.
func (s *Session) steamPageRedirect(r *http.Request) bool {
	prev := r.Response
	if !s.source.steamAppPage() || responseRoute(prev).session != s || !redirectStatus(prev.StatusCode) ||
		prev.Request.URL.RequestURI() != s.target.SteamURI || s.source.Origin(r.URL) != 0 || r.URL.ForceQuery || r.URL.RawQuery != "" {
		return false
	}
	location, err := prev.Location()
	if err != nil || location.String() != r.URL.String() {
		return false
	}
	suffix, ok := strings.CutPrefix(r.URL.Path, s.source.FixedPath)
	slug := strings.TrimSuffix(suffix, "/")
	return ok && slug != "" && !strings.ContainsFunc(slug, func(c rune) bool {
		return c != '-' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
	})
}

func (s *Session) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == "" {
		r = r.Clone(r.Context())
		r.Method = http.MethodGet
	}
	stage, _ := r.Context().Value(rdapStageKey{}).(int16)
	origin := s.source.Origin(r.URL)
	if s.source.RDAP && (stage == RDAPBootstrap || stage == RDAPLookup) && r.URL.String() == BootstrapURL && r.Method == http.MethodGet {
		origin = 0
	}
	if s.source.WebMethod != "" && (s.source.webURL(r.URL, s.target.Origin) && WebRequestURI(r.URL.RequestURI()) ||
		s.redirectFrom(r.Response, r.URL)) {
		origin = 0
	}
	policyOrigin, _ := r.Context().Value(robotsCheckKey{}).(string)
	if policyOrigin != "" && s.source.RespectRobots && s.source.webURL(r.URL, policyOrigin) && r.URL.RequestURI() == RobotsPath {
		origin = 0
	}
	fixedPath, steamURI := s.source.FixedPath, s.target.SteamURI
	if s.source.Steam && origin == 1 {
		fixedPath, steamURI = s.source.SteamSupplementPath, s.target.SteamSupplementURI
	}
	if r.Response != nil && s.steamPageRedirect(r) {
		fixedPath, steamURI = r.URL.EscapedPath(), r.URL.RequestURI()
	} else if s.source.Steam && r.Response != nil {
		return nil, ErrPolicy
	}
	if fixedPath != "" && (r.URL.EscapedPath() != fixedPath || r.Method != http.MethodGet) {
		origin = -1
	}
	if s.source.Steam && r.URL.RequestURI() != steamURI {
		origin = -1
	}
	if origin < 0 || (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		(r.Host != "" && r.Host != r.URL.Host) || (r.Body != nil && r.Body != http.NoBody) ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 ||
		len(r.URL.RequestURI()) > 2048 || len(r.Header) > 32 {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, ErrPolicy
	}
	headerBytes := 0
	for k, values := range r.Header {
		if !allowedHeader(k) || ((s.source.WebMethod != "" || s.source.RDAP || s.source.Steam) && !slices.Contains([]string{"accept", "accept-language", "user-agent"}, strings.ToLower(k))) {
			return nil, ErrPolicy
		}
		for _, value := range values {
			headerBytes += len(k) + len(value)
		}
	}
	if headerBytes > 8<<10 {
		return nil, ErrPolicy
	}
	if s.source.RespectRobots && policyOrigin == "" {
		if err := s.checkRobots(r); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	if s.closed || s.ctx.Err() != nil {
		s.mu.Unlock()
		return nil, context.Canceled
	}
	s.calls.Add(1)
	s.mu.Unlock()
	defer s.calls.Done()
	ctx, cancel := context.WithCancel(s.ctx)
	stop := context.AfterFunc(r.Context(), cancel)
	cleanup := func() { stop(); cancel() }
	if r.Context().Err() != nil {
		cleanup()
		return nil, context.Canceled
	}
	// Reserve the accepted body limit plus bounded application HTTP metadata.
	requestBytes := int64(headerBytes + len(r.URL.RequestURI()) + len(r.URL.Host) + 256)
	if stage == RDAPLookup {
		requestBytes += 800 // Reserve the bounded registry URL before it is known.
	}
	wireBudget := requestBytes + s.source.MaxBodyBytes + responseHeaderLimit
	path, err := s.pool.reserve(s.plan, s.source, s.operation, wireBudget)
	if err != nil {
		cleanup()
		return nil, err
	}
	res, err := s.send(ctx, r, path, stage, requestBytes, cleanup)
	if err != nil {
		cleanup()
	}
	return res, err
}

func (s *Session) send(ctx context.Context, r *http.Request, path reservation, stage int16, requestBytes int64, cleanup func()) (*http.Response, error) {
	s.mu.Lock()
	if s.sent >= s.source.MaxRequests {
		s.mu.Unlock()
		s.pool.release(path, 0, nil, false)
		return nil, ErrBudget
	}
	admission, err := s.admit(ctx, Request{PathID: path.path.ID, Method: r.Method, RDAPStage: stage})
	if err != nil {
		s.mu.Unlock()
		s.pool.release(path, 0, nil, false)
		return nil, err
	}
	s.sent++
	s.mu.Unlock()
	wire, cancel := context.WithTimeout(ctx, s.timeout)
	var metadataBytes int64
	var wireStarted time.Time
	var httpStatus int
	finish := func(u Usage, networkErr error, reached bool) {
		cancel()

		var measured string
		if !wireStarted.IsZero() && ctx.Err() == nil {
			if reached {
				measured = "ok"
			} else if u.Outcome == "transport" || networkErr != nil {
				measured = "transport_failure"
			}
		}
		s.pool.releaseMeasured(path, min(path.maxBytes, metadataBytes+u.Bytes), networkErr, reached, measured, time.Since(wireStarted))
		u.HTTPStatus = httpStatus
		admission.Complete(u)
	}
	if wire.Err() != nil {
		finish(Usage{Outcome: "transport", FailureStage: "request_deadline"}, nil, false)
		return nil, ErrUnavailable
	}
	metadataBytes = requestBytes
	if stage == RDAPLookup {
		domain, err := RegistrableDomain(s.target.Origin)
		endpoint, endpointErr := RegistryEndpoint(admission.Endpoint, domain)
		if err != nil || endpointErr != nil {
			finish(Usage{Outcome: "policy"}, nil, false)
			return nil, ErrPolicy
		}
		r = r.Clone(r.Context())
		r.URL, r.Host = endpoint, ""
	}
	var tlsHandshake, connected, wroteRequest atomic.Bool
	trace := &httptrace.ClientTrace{
		TLSHandshakeStart: func() { tlsHandshake.Store(true) },
		TLSHandshakeDone:  func(_ tls.ConnectionState, err error) { tlsHandshake.Store(err != nil) },
		GotConn:           func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteRequest:      func(info httptrace.WroteRequestInfo) { wroteRequest.Store(info.Err == nil) },
	}
	requestCtx := httptrace.WithClientTrace(wire, trace)
	requestCtx = context.WithValue(requestCtx, dialLifetimeKey{}, requestCtx)
	request := r.Clone(requestCtx)
	// HTTP/1's automatic replay requires either an absent body or GetBody.
	// This EOF-only body is omitted from the wire for GET/HEAD, but prevents
	// both stale-connection retry branches. Every request must pass local admission.
	request.Body = io.NopCloser(strings.NewReader(""))
	request.GetBody = nil
	wireStarted = time.Now()
	res, err := path.transport.RoundTrip(request)
	if err != nil {
		wireErr := wire.Err()
		failureStage := "connection"
		switch {
		case errors.Is(err, errResolve):
			failureStage = "dns"
		case errors.Is(err, ErrProxy):
			failureStage = "proxy_connect"
		case tlsHandshake.Load():
			failureStage = "tls_handshake"
		case wroteRequest.Load():
			failureStage = "response_headers"
		case connected.Load():
			failureStage = "request_write"
		}
		if errors.Is(err, ErrPolicy) {
			finish(Usage{Outcome: "policy", FailureStage: failureStage}, nil, false)
			return nil, ErrPolicy
		}
		finish(Usage{Outcome: "transport", FailureStage: failureStage}, err, false)
		if parentErr := ctx.Err(); parentErr != nil {
			return nil, parentErr
		}
		if s.source.WebMethod != "" || s.source.RDAP || s.source.Steam {
			var verify *tls.CertificateVerificationError
			if errors.As(err, &verify) {
				var invalid x509.CertificateInvalidError
				var hostname x509.HostnameError
				var authority x509.UnknownAuthorityError
				switch {
				case errors.As(verify.Err, &hostname):
					return nil, ErrTLSName
				case errors.As(verify.Err, &invalid) && invalid.Reason == x509.Expired:
					return nil, ErrTLSExpired
				case errors.As(verify.Err, &authority):
					return nil, ErrTLSUntrusted
				default:
					return nil, ErrTLSVerify
				}
			}
			if errors.Is(wireErr, context.DeadlineExceeded) && !errors.Is(err, ErrPolicy) {
				return nil, context.DeadlineExceeded
			}
			if errors.Is(err, ErrProxy) {
				return nil, ErrProxy
			}
		}
		if s.source.WebMethod != "" || s.source.FixedPath != "" || s.source.RDAP {
			var timeout net.Error
			if errors.Is(wireErr, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
				return nil, context.DeadlineExceeded
			}
		}
		if errors.Is(err, errConnect) || errors.Is(err, ErrPolicy) {
			return nil, err
		}
		return nil, ErrUnavailable
	}
	httpStatus = res.StatusCode
	metadataBytes += int64(len(res.Status) + 16)
	for key, values := range res.Header {
		for _, value := range values {
			metadataBytes += int64(len(key) + len(value) + 4)
		}
	}
	outcome := classify(res.StatusCode)
	res.Request = r.WithContext(context.WithValue(r.Context(), responseContextKey{}, responseContext{s, path.path.Path()}))
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if s.source.Steam && res.StatusCode >= 200 && res.StatusCode < 300 && media == "text/html" && !slices.Contains(s.source.ContentTypes, media) {
		_ = res.Body.Close()
		finish(Usage{Outcome: "denied"}, nil, true)
		cleanup()
		return nil, ErrUpstreamBlocked
	}
	if outcome == "throttled" || outcome == "denied" || TemporaryStatus(res.StatusCode) {
		_ = res.Body.Close()
		usage := Usage{Outcome: outcome}
		if outcome == "throttled" {
			header := res.Header.Get("Retry-After")
			usage.ThrottleSeconds = retryAfterSeconds(header)
			usage.RetryAfter = retryAfterDuration(header)
		}
		finish(usage, nil, true)
		cleanup()
		res.Body, res.ContentLength = http.NoBody, 0
		return res, nil
	}
	kind := media
	if stage == RDAPBootstrap && res.StatusCode == http.StatusOK {
		if kind != "application/json" {
			_ = res.Body.Close()
			finish(Usage{Outcome: "policy"}, nil, true)
			return nil, ErrBootstrapUnavailable
		}
		body := &responseBody{inner: res.Body, ctx: wire, limit: RDAPMaxBytes, status: outcome, finish: func(usage Usage) {}}
		res.Body = body
		data, err := ReadBounded(res, RDAPMaxBytes, false)
		_ = body.Close()
		res.Body = http.NoBody
		usage := Usage{Outcome: outcome, Bytes: body.read.Load()}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrBodyInterrupted) {
			usage.FailureStage = "response_body"
			finish(usage, nil, true)
			cleanup()
			return nil, err
		}
		if err == nil && jsontext.Value(data).IsValid() {
			usage.Bootstrap = data
		} else {
			usage.Outcome = "policy"
		}
		finish(usage, nil, true)
		cleanup()
		if usage.Bootstrap == nil {
			return nil, ErrBootstrapUnavailable
		}
		return res, nil
	}
	if s.source.WebMethod == "" && !s.source.RDAP && (res.StatusCode < 200 || res.ContentLength > s.source.MaxBodyBytes ||
		(res.StatusCode >= 200 && res.StatusCode < 300 && res.StatusCode != 204 && r.Method != http.MethodHead &&
			!slices.Contains(s.source.ContentTypes, kind)) || res.Header.Get("Content-Encoding") != "") {
		res.Body.Close()
		if outcome == "success" {
			outcome = "policy"
		}
		finish(Usage{Outcome: outcome}, nil, true)
		if s.source.FixedPath != "" {
			if s.source.Steam && res.ContentLength > s.source.MaxBodyBytes {
				return nil, ErrBudget
			}
			return nil, ErrResponse
		}
		return nil, ErrPolicy
	}
	s.calls.Add(1)
	body := &responseBody{
		inner: res.Body, ctx: wire, limit: s.source.MaxBodyBytes, status: outcome,
		finish: func(usage Usage) {
			defer s.calls.Done()
			defer cleanup()
			finish(usage, nil, true)
		},
	}
	context.AfterFunc(wire, body.timeout)
	res.Body = body
	// The returned response must not expose the private transport request.
	return res, nil
}

func retryAfterSeconds(value string) int32 {
	if n, err := strconv.ParseUint(value, 10, 32); err == nil {
		return int32(min(n, 300))
	}
	if t, err := http.ParseTime(value); err == nil {
		return int32(min(max(0, time.Until(t).Seconds()), 300))
	}
	return 0
}

func retryAfterDuration(value string) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(n, uint64((1<<63-1)/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(t))
	}
	return 0
}

// TemporaryStatus reports HTTP errors with established transient semantics.
func TemporaryStatus(status int) bool {
	switch status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func classify(status int) string {
	switch {
	case status == 429:
		return "throttled"
	case status == 401 || status == 403:
		return "denied"
	case status >= 200 && status < 400:
		return "success"
	default:
		return "upstream"
	}
}

type responseBody struct {
	inner    io.ReadCloser
	ctx      context.Context
	limit    int64
	status   string
	readMu   sync.Mutex
	read     atomic.Int64
	once     sync.Once
	closeErr error
	finish   func(Usage)
}

func (b *responseBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.readMu.Lock()
	defer b.readMu.Unlock()
	left := b.limit - b.read.Load()
	n, err := b.inner.Read(p[:min(int64(len(p)), left+1)])
	if int64(n) > left {
		b.read.Add(left)
		b.done("policy", "")
		return int(left), ErrBudget
	}
	b.read.Add(int64(n))
	if err == io.EOF {
		b.done(b.status, "")
	} else if err != nil {
		err = ErrBodyInterrupted
		if b.ctx != nil && b.ctx.Err() != nil {
			err = b.ctx.Err()
		}
		b.timeout()
	}
	return n, err
}

func (b *responseBody) timeout() {
	status := b.status
	if status == "success" {
		status = "transport"
	}
	b.done(status, "response_body")
}

func (b *responseBody) Close() error { return b.done(b.status, "") }

func (b *responseBody) done(status, failureStage string) error {
	b.once.Do(func() {
		if b.inner.Close() != nil {
			b.closeErr = ErrUnavailable
		}
		b.finish(Usage{Outcome: status, Bytes: b.read.Load(), FailureStage: failureStage})
	})
	return b.closeErr
}
