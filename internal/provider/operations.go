package provider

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

type Conditions struct {
	Language     string      `json:"language,omitempty"`
	Market       string      `json:"market,omitempty"`
	EgressRegion string      `json:"egress_region,omitempty"`
	EgressSet    string      `json:"egress_set,omitempty"`
	Resolver     string      `json:"resolver,omitempty"`
	Window       EventWindow `json:"window,omitzero"`
}

type Request struct {
	Provider string         `json:"provider"`
	Kind     string         `json:"kind"`
	Key      string         `json:"key"`
	Scope    Conditions     `json:"scope"`
	Params   jsontext.Value `json:"params,omitzero"`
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

var operations = compileOperations()

func compileOperations() map[string]Operation {
	all := append(steamOperations(), webOperations()...)
	byKind := make(map[string]Operation, len(all))
	for _, op := range all {
		byKind[op.Kind] = op
	}
	return byKind
}

func Class(kind string) string { return operations[kind].Class }

func KindsForProvider(provider string) []string {
	var kinds []string
	for kind := range operations {
		if strings.HasPrefix(kind, provider+".") {
			kinds = append(kinds, kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

// MaxRequests is an upper bound for one execution, excluding caller retries.
func MaxRequests(request Request) int {
	op, task, err := prepare(request)
	if err != nil {
		return 0
	}
	if request.Kind == "web.dns" {
		return len(op.Policy.Scopes(task))
	}
	return int(op.Network.MaxRequests)
}

// MaxRequestsForKind is the upper bound for the default request.
func MaxRequestsForKind(kind string) int {
	if op, ok := operations[kind]; ok {
		return int(op.Network.MaxRequests)
	}
	return 0
}

func prepare(request Request) (Operation, SourceRequest, error) {
	op, ok := operations[request.Kind]
	source, _, _ := strings.Cut(request.Kind, ".")
	s := request.Scope
	scope := Scope{
		Locale:       strings.ToLower(strings.ReplaceAll(s.Language, "_", "-")),
		Region:       strings.ToLower(s.Market),
		EgressRegion: strings.ToLower(s.EgressRegion),
	}
	if !ok || source != request.Provider || len(request.Key) > 1024 || !scope.Valid() ||
		(s.Resolver != "" && (request.Kind != "web.dns" || s.Resolver != "google-public-dns")) ||
		(source == "web" && (s.Market != "" || s.Language != "" && request.Kind != "web.http")) {
		return Operation{}, SourceRequest{}, ErrRequest
	}
	key, err := op.NormalizeSource(request.Key)
	if err != nil || (op.Network.WebMethod != "" && !op.Network.WebTarget(key)) {
		return Operation{}, SourceRequest{}, ErrRequest
	}
	params, err := normalizeRequestParams(request, op)
	if err != nil {
		return Operation{}, SourceRequest{}, ErrRequest
	}
	if source == "steam" {
		scope, err = NormalizeSteamScope(request.Kind, params, scope)
		if err != nil || SteamRequestURI(request.Kind, key, params) == "" {
			return Operation{}, SourceRequest{}, ErrRequest
		}
	}
	if request.Kind == SteamLinks {
		network := *op.Network
		network.FixedPath = SteamRequestURI(request.Kind, key, params)
		op.Network = &network
	}
	return op, SourceRequest{Kind: op.Kind, ExternalKey: key, Params: params, Scope: scope}, nil
}

func normalizeRequestParams(request Request, op Operation) (jsontext.Value, error) {
	raw := request.Params
	if len(raw) == 0 {
		raw = jsontext.Value("{}")
	}
	switch request.Kind {
	case "steam.price", "steam.details", "steam.assets", "steam.events":
		if _, err := Object[struct{}](raw); err != nil {
			return nil, err
		}
		if request.Kind == "steam.events" {
			raw, _ = json.Marshal(steamEventsParams{Language: request.Scope.Language, EventWindow: request.Scope.Window})
			return op.NormalizeParams(raw)
		}
		raw, _ = json.Marshal(steamDetailsParams{Language: request.Scope.Language, Country: request.Scope.Market})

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
	return normalize(op, task, op.Execute(ctx, task, client))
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
	return normalize(op, task, result)
}

func normalize(op Operation, task SourceRequest, result Result) (Result, error) {
	policy := op.Policy
	expected := policy.Scopes(task)
	required := len(expected)
	optionalTLS := false
	if op.Kind == "web.http" {
		if scope, ok := WebHTTPTLSScope(task); ok {
			expected = append(expected, scope)
			optionalTLS = true
		}
	}
	if len(result.Sections) > len(expected) || len(expected) > MaxSegments ||
		(result.Code != "" && !Identifier(result.Code)) {
		return Result{}, ErrResult
	}
	result.Sections = slices.Clone(result.Sections)
	var usable, complete, totalBytes int
	var httpAt, tlsAt time.Time
	for i := range result.Sections {
		s := &result.Sections[i]
		idx := slices.IndexFunc(expected, func(scope SectionScope) bool {
			return scope.Kind == s.Kind && maps.Equal(scope.Dimensions, s.Dimensions)
		})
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
		} else if isValid {
			usable++
			partial := task.Kind == "web.http" && s.Kind == "html" && WebHTMLPrefix(s.Data) ||
				strings.HasPrefix(task.Kind, "steam.") && SteamSectionPartial(*s)
			if s.Kind == "http" && (result.Code == "body_timeout" || result.Code == "body_interrupted") {
				observation, _ := ResultObject[httpEvidence](s.Data)
				partial = observation.BodyIssue == result.Code
			}
			if !partial {
				complete++
			}
			if optionalTLS && s.Kind == "http" {
				httpAt = s.ObservedAt
			}
		}
		totalBytes += len(s.Data)
	}
	if totalBytes > MaxCompletionBody || !tlsAt.IsZero() && !tlsAt.Equal(httpAt) ||
		(result.State == "succeeded" && (complete != required || result.Code != "")) ||
		(result.State == "partial" && (usable == 0 || complete == required || result.Code == "")) ||
		(result.State == "failed" && (usable != 0 || result.Code == "")) ||
		!slices.Contains([]string{"succeeded", "partial", "failed"}, result.State) {
		return Result{}, ErrResult
	}
	return result, nil
}

func normalizeSection(policy *ResultPolicy, task SourceRequest, scope SectionScope, s *Section) (bool, error) {
	limit := policy.MaxDataBytes
	if policy.ScopeBudget != nil {
		limit = policy.ScopeBudget(scope)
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
