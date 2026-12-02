// Package collectors dispatches the compiled V2 collection operations.
package collectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/provider"
)

const (
	SteamStorefront = "steam_storefront"
	SteamWebAPI     = "steam_web_api"
	WebHTTP         = "web_http"
	DNSResolver     = "dns_resolver"
	RDAP            = "rdap"
)

var (
	ErrRequest = errors.New("invalid collection request")
	ErrResult  = errors.New("invalid collection result")
)

type Scope struct {
	Language     string `json:"language,omitempty"`
	Market       string `json:"market,omitempty"`
	EgressRegion string `json:"egress_region,omitempty"`
	EgressSet    string `json:"egress_set,omitempty"`
	Resolver     string `json:"resolver,omitempty"`
}

type Request struct {
	Provider  string         `json:"provider"`
	Kind      string         `json:"kind"`
	Key       string         `json:"key"`
	Scope     Scope          `json:"scope"`
	Params    jsontext.Value `json:"params,omitzero"`
	AssetPage jsontext.Value `json:"asset_page,omitzero"`
}

type Result struct {
	State        string    `json:"state"`
	Code         string    `json:"code,omitempty"`
	EgressRegion string    `json:"egress_region,omitempty"`
	Sections     []Section `json:"sections"`
}

type Section struct {
	Kind         string            `json:"kind"`
	Dimensions   map[string]string `json:"dimensions,omitempty"`
	State        string            `json:"state"`
	Evidence     string            `json:"evidence,omitempty"`
	Data         jsontext.Value    `json:"data,omitzero"`
	ObservedAt   time.Time         `json:"observed_at"`
	SemanticHash string            `json:"semantic_hash,omitempty"`
}

type operation struct {
	provider.Capability
	resource provider.Resource
}

var operations = compiledOperations()

func compiledOperations() map[string]operation {
	operations := make(map[string]operation)
	for _, m := range provider.Builtins() {
		for _, c := range m.Capabilities {
			if Class(c.Capability) == "" || c.RequestSchema != 1 || c.Execute == nil {
				continue
			}
			if c.Capability == "steam.details" {
				if c.Offer.Key() != provider.SteamDetailsV3Key {
					continue
				}
			} else if c.OutputSchema != 1 {
				continue
			}
			for _, r := range m.Resources {
				if r.Name == c.Resource {
					operations[c.Capability] = operation{c, r}
					break
				}
			}
		}
	}
	return operations
}

func Class(kind string) string {
	switch kind {
	case "steam.details", "steam.events":
		return SteamStorefront
	case "steam.assets", "steam.players", "steam.news", "steam.catalog":
		return SteamWebAPI
	case "web.http", "web.tls", "web.robots", "web.sitemap", "web.assets":
		return WebHTTP
	case "web.dns":
		return DNSResolver
	case "web.rdap":
		return RDAP
	default:
		return ""
	}
}

// MaxRequests is an upper bound for one execution, excluding caller retries.
func MaxRequests(request Request) int {
	op, task, err := prepare(request)
	if err != nil {
		return 0
	}
	if request.Kind == "web.dns" {
		return len(op.Observation.Scopes(task))
	}
	limit := compiledRequestLimit(op)
	if request.Kind == "web.assets" && len(request.AssetPage) > 0 {
		limit -= int(operations["web.http"].Network.MaxRequests)
	}
	return limit
}

// MaxRequestsForKind is the upper bound for default Plan Work before source materialization.
func MaxRequestsForKind(kind string) int {
	op, ok := operations[kind]
	if !ok {
		return 0
	}
	return compiledRequestLimit(op)
}

func compiledRequestLimit(op operation) int {
	n := int(op.Network.MaxRequests)
	if op.Network.Robots {
		n += int(operations["web.robots"].Network.MaxRequests)
	}
	if op.Capability.Capability == "web.assets" {
		n += int(operations["web.http"].Network.MaxRequests + op.Network.MaxRequests)
	}
	return n
}

func prepare(request Request) (operation, provider.Task, error) {
	op, ok := operations[request.Kind]
	source, _, _ := strings.Cut(request.Kind, ".")
	s := request.Scope
	scope := provider.Scope{
		Locale:       strings.ToLower(strings.ReplaceAll(s.Language, "_", "-")),
		Region:       strings.ToLower(s.Market),
		EgressRegion: strings.ToLower(s.EgressRegion),
	}
	if !ok || source != request.Provider || len(request.Key) > 1024 || !scope.Valid() ||
		(s.Resolver != "" && (request.Kind != "web.dns" || s.Resolver != "google-public-dns")) ||
		(source == "web" && (s.Market != "" || s.Language != "" && request.Kind != "web.http" && request.Kind != "web.assets")) {
		return operation{}, provider.Task{}, ErrRequest
	}
	key, err := op.resource.Normalize(request.Key)
	if err != nil || (op.Network.WebMethod != "" && !op.Network.WebTarget(key)) {
		return operation{}, provider.Task{}, ErrRequest
	}
	if op.Network.RDAP {
		key, err = egress.RegistrableDomain(key)
		if err != nil {
			return operation{}, provider.Task{}, ErrRequest
		}
	}
	params, err := normalizeRequestParams(request, op)
	if err != nil {
		return operation{}, provider.Task{}, ErrRequest
	}
	if source == "steam" {
		scope, err = provider.NormalizeSteamScope(request.Kind, params, scope)
		if err != nil || provider.SteamRequestURI(request.Kind, key, params) == "" {
			return operation{}, provider.Task{}, ErrRequest
		}
	}
	return op, provider.Task{Provider: source, Resource: op.Resource, ExternalKey: key,
		Namespace: "collection", Offer: op.Offer, Params: params, Scope: scope}, nil
}

func normalizeRequestParams(request Request, op operation) (jsontext.Value, error) {
	raw := request.Params
	if len(raw) == 0 {
		raw = jsontext.Value("{}")
	}
	switch request.Kind {
	case "steam.details", "steam.assets", "steam.events":
		if _, err := provider.Object[struct{}](raw); err != nil {
			return nil, err
		}
		fields := map[string]string{"language": request.Scope.Language}
		if request.Kind != "steam.events" {
			fields["store_country"] = request.Scope.Market
		}
		raw, _ = json.Marshal(fields)
	case "web.assets":
		// Candidate provenance is derived from a fresh homepage by the
		// production executor. The caller cannot supply a path or ID.
		if _, err := provider.Object[struct{}](raw); err != nil {
			return nil, err
		}
	}
	return op.NormalizeParams(raw)
}

// Collect executes the operation using a scoped provider client. Production
// callers use Executor, which supplies the scoped transport and admission.
func Collect(ctx context.Context, req Request, client egress.Client) (Result, error) {
	op, task, err := prepare(req)
	if err != nil || client == nil {
		return Result{}, ErrRequest
	}
	ctx, cancel := context.WithTimeout(ctx, op.Timeout)
	defer cancel()
	if req.Kind == "web.assets" {
		return runAssets(task, req.AssetPage, func(op operation, task provider.Task) (Result, error) { return collect(ctx, op, task, client) })
	}
	return collect(ctx, op, task, client)
}

func collect(ctx context.Context, op operation, task provider.Task, client egress.Client) (Result, error) {
	result := op.Execute(ctx, task, client)
	out := Result{State: result.State, Code: result.Code, Sections: make([]Section, 0, len(result.Segments))}
	for _, s := range result.Segments {
		dimensions := maps.Clone(s.Scope.Dimensions)
		kind := dimensions["section"]
		delete(dimensions, "section")
		out.Sections = append(out.Sections, Section{
			Kind: kind, Dimensions: dimensions, State: s.State, Evidence: s.Evidence,
			Data: s.Data, ObservedAt: s.ObservedAt,
		})
	}
	return normalize(op, task, out)
}

// Normalize validates an independently received result against its Work and
// derives the semantic hashes used for content deduplication.
func Normalize(req Request, result Result) (Result, error) {
	op, task, err := prepare(req)
	if err != nil {
		return Result{}, err
	}
	if result.EgressRegion != "" {
		if task.Scope.EgressRegion != "" && !strings.EqualFold(task.Scope.EgressRegion, result.EgressRegion) {
			return Result{}, ErrResult
		}
		task.Scope.EgressRegion = result.EgressRegion
		if !task.Scope.Valid() {
			return Result{}, ErrResult
		}
	}
	if req.Kind == "web.assets" {
		return normalizeAssets(op, task, result)
	}
	return normalize(op, task, result)
}

func normalize(op operation, task provider.Task, result Result) (Result, error) {
	policy := op.Observation
	expected := policy.Scopes(task)
	required := len(expected)
	optionalTLS := false
	if op.Capability.Capability == "web.http" {
		if scope, ok := provider.WebHTTPTLSScope(task); ok {
			expected = append(expected, scope)
			optionalTLS = true
		}
	}
	if len(result.Sections) > len(expected) || len(expected) > provider.MaxSegments ||
		(result.Code != "" && !provider.Identifier(result.Code)) {
		return Result{}, ErrResult
	}
	result.Sections = slices.Clone(result.Sections)
	var valid, totalBytes int
	var httpAt, tlsAt time.Time
	for i := range result.Sections {
		s := &result.Sections[i]
		dims := maps.Clone(s.Dimensions)
		if dims == nil {
			dims = make(map[string]string)
		}
		if _, exists := dims["section"]; exists {
			return Result{}, ErrResult
		}
		dims["section"] = s.Kind
		idx := slices.IndexFunc(expected, func(scope provider.SegmentScope) bool { return maps.Equal(scope.Dimensions, dims) })
		if idx == -1 || s.ObservedAt.Year() < 1970 || s.ObservedAt.After(time.Now().Add(2*time.Minute)) {
			return Result{}, ErrResult
		}
		scope := expected[idx]
		expected = slices.Delete(expected, idx, idx+1)
		isValid, err := normalizeSection(policy, task, scope, s)
		if err != nil {
			return Result{}, err
		}
		if optionalTLS && s.Kind == "tls" {
			if !isValid || s.State != "present" {
				return Result{}, ErrResult
			}
			tlsAt = s.ObservedAt
		} else if isValid && !(op.Capability.Capability == "web.http" && s.Kind == "html" && provider.WebHTMLPrefix(s.Data)) {
			valid++
			if optionalTLS && s.Kind == "http" {
				httpAt = s.ObservedAt
			}
		}
		totalBytes += len(s.Data)
	}
	if totalBytes > provider.MaxCompletionBody || !tlsAt.IsZero() && !tlsAt.Equal(httpAt) ||
		(result.State == "succeeded" && (valid != required || result.Code != "")) ||
		(result.State == "partial" && (valid == 0 || valid == required || result.Code == "")) ||
		(result.State == "failed" && (valid != 0 || result.Code == "")) ||
		!slices.Contains([]string{"succeeded", "partial", "failed"}, result.State) {
		return Result{}, ErrResult
	}
	return result, nil
}

func normalizeSection(policy *provider.ObservationPolicy, task provider.Task, scope provider.SegmentScope, s *Section) (bool, error) {
	limit := policy.MaxDataBytes
	if policy.ScopeBudget != nil {
		limit, _ = policy.ScopeBudget(scope)
	}
	if len(s.Data) > limit {
		return false, ErrResult
	}
	s.ObservedAt = s.ObservedAt.UTC()
	s.SemanticHash = ""
	switch s.State {
	case "present", "confirmed_empty":
		if (s.State == "present" && s.Evidence != "") ||
			(s.State == "confirmed_empty" && (policy.EmptyEvidence == "" || s.Evidence != policy.EmptyEvidence)) {
			return false, ErrResult
		}
		data, semantic, err := policy.NormalizeScopedData(task, scope, s.State, s.Data)
		if err != nil || len(data) > limit || len(semantic) > limit || !semantic.IsValid() {
			return false, ErrResult
		}
		digest := sha256.New()
		digest.Write([]byte(s.State))
		digest.Write([]byte{0})
		digest.Write(semantic)
		s.Data, s.SemanticHash = data, hex.EncodeToString(digest.Sum(nil))
		return true, nil
	case "unavailable", "invalid", "not_covered":
		if s.Evidence != "" && (s.State == "not_covered" || !slices.Contains(policy.DiagnosticEvidence, s.Evidence)) {
			return false, ErrResult
		}
		if len(s.Data) != 0 {
			if s.Evidence == "" || policy.NormalizeDiagnosticData == nil {
				return false, ErrResult
			}
			data, err := policy.NormalizeDiagnosticData(s.Evidence, s.Data)
			if err != nil || len(data) > limit {
				return false, ErrResult
			}
			s.Data = data
		}
		return false, nil
	default:
		return false, ErrResult
	}
}

// KindsForClass provides compiled dispatch candidates for Center admission.
func KindsForClass(class string) []string {
	var kinds []string
	for kind := range operations {
		if Class(kind) == class {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}
