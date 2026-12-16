package collection

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
	"github.com/librecosta/harvest/internal/registry"
)

const maxRequestSources = 40

const (
	requestLifetime    = 24 * time.Hour
	ExecutionPrefill   = "prefill"
	ExecutionManual    = "manual"
	ExecutionInitial   = "initial"
	ExecutionScheduled = "scheduled"
	ExecutionBackfill  = "backfill"
)

var ErrRequestLimit = errors.New("collection request limit reached")
var ErrInventoryMember = fmt.Errorf("%w: source is outside the product inventory", ErrInvalid)

type RequestSpec struct {
	Execution  string   `json:"execution"`
	SourceKeys []string `json:"source_keys"`
	Kinds      []string `json:"kinds"`
	Refresh    bool     `json:"refresh,omitempty"`
	History    bool     `json:"history,omitempty"`
	WebContent bool     `json:"web_content,omitempty"`
}

type CollectionRequest struct {
	ID        uuid.UUID     `json:"id"`
	Provider  string        `json:"provider"`
	Execution string        `json:"execution"`
	State     string        `json:"state"`
	ExpiresAt time.Time     `json:"expires_at"`
	Items     []RequestWork `json:"items"`
}

type RequestWork struct {
	RunID        uuid.UUID  `json:"run_id"`
	Kind         string     `json:"kind"`
	SourceKey    string     `json:"source_key"`
	Scope        Scope      `json:"scope"`
	State        string     `json:"state"`
	Reason       string     `json:"reason,omitempty"`
	Reused       bool       `json:"reused"`
	Worker       string     `json:"worker,omitempty"`
	EgressGroup  string     `json:"egress_group,omitempty"`
	ActualRegion string     `json:"actual_region,omitempty"`
	ActualSet    string     `json:"actual_set,omitempty"`
	FailureStage string     `json:"failure_stage,omitempty"`
	Redispatched bool       `json:"redispatched,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	EndedAt      *time.Time `json:"finished_at,omitempty"`
}

type PrefillResult struct {
	Section    string         `json:"section"`
	Condition  string         `json:"condition_key"`
	ObservedAt time.Time      `json:"observed_at"`
	Data       jsontext.Value `json:"data"`
}

func requestSource(provider, raw string) (string, error) {
	resource := "app"
	if provider == "web" {
		resource = "origin"
	}
	if len(raw) > 2048 {
		return "", ErrInvalid
	}
	key, err := registry.NormalizeCollectionSource(provider, resource, strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("%w: invalid %s source", ErrInvalid, provider)
	}
	return key, nil
}

func businessKinds(name string) []string { return provider.KindsForProvider(name) }

func kindSources(kind string, keys []string) []string {
	set := make(map[string]bool)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		switch kind {
		case "web.tls":
			if !strings.HasPrefix(key, "https://") {
				continue
			}
		case "web.dns":
			key, _ = provider.WebDomainKeys(key)
		case "web.rdap":
			_, key = provider.WebDomainKeys(key)
		}
		if key == "" {
			continue
		}
		if !set[key] {
			out = append(out, key)
			set[key] = true
		}
	}
	return out
}

func (input RequestSpec) validate(provider string) ([]string, []string, error) {
	if input.Execution != ExecutionManual && input.Execution != ExecutionPrefill && input.Execution != ExecutionInitial ||
		len(input.SourceKeys) == 0 || len(input.SourceKeys) > maxRequestSources || input.WebContent && provider != "web" {
		return nil, nil, ErrInvalid
	}
	kinds := slices.Clone(input.Kinds)
	if input.Execution == ExecutionPrefill {
		prefill := provider + ".http"
		if provider == "steam" {
			prefill = "steam.details"
		}
		if len(kinds) > 0 && (len(kinds) != 1 || kinds[0] != prefill) {
			return nil, nil, ErrInvalid
		}
		kinds = []string{prefill}
	}
	if len(kinds) == 0 || len(kinds) > len(businessKinds(provider)) {
		return nil, nil, ErrInvalid
	}
	for _, kind := range kinds {
		if !slices.Contains(businessKinds(provider), kind) {
			return nil, nil, ErrInvalid
		}
	}
	if input.History && !slices.Contains(kinds, "steam.events") {
		return nil, nil, ErrInvalid
	}
	slices.Sort(kinds)
	keys := make([]string, 0, len(input.SourceKeys))
	for _, raw := range input.SourceKeys {
		key, err := requestSource(provider, raw)
		if err != nil {
			return nil, nil, err
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return slices.Compact(keys), slices.Compact(kinds), nil
}

func defaultScopes(kind string) []Scope {
	switch kind {
	case "steam.price":
		return []Scope{{Language: "schinese", Market: "HK"}}
	case "steam.details", "steam.assets":
		return []Scope{{Language: "schinese", Market: "CN"}, {Language: "english", Market: "US"}}
	case "steam.events":
		return []Scope{{Language: "schinese"}, {Language: "english"}}
	case "web.dns":
		return []Scope{{Resolver: "google-public-dns"}}
	default:
		return []Scope{{}}
	}
}

func requestScopes(ctx context.Context, q *queries.Queries, provider, kind string, input RequestSpec) ([]Scope, error) {
	if input.History && kind == "steam.events" {
		// Backfill both requested languages even if a scheduled plan uses only one.
		return normalizedRequestScopes(kind, defaultScopes(kind))
	}
	if provider == "web" && kind == "web.http" && (input.Execution == ExecutionPrefill || input.WebContent) {
		return []Scope{{}}, nil
	}
	data, err := q.CollectionPlanScopes(ctx, queries.CollectionPlanScopesParams{Provider: provider, Kind: kind})
	if errors.Is(err, pgx.ErrNoRows) {
		return normalizedRequestScopes(kind, defaultScopes(kind))
	}
	if err != nil {
		return nil, err
	}
	var scopes []Scope
	if err := json.Unmarshal(data, &scopes); err != nil {
		return nil, err
	}
	if input.Execution != ExecutionPrefill || kind != "steam.details" {
		return normalizedRequestScopes(kind, scopes)
	}
	// Reuse the same conditions as the periodic plan where possible. Keep one
	// request for each editorial language, even when the plan omits a language.
	prefill := defaultScopes(kind)
	for i, scope := range prefill {
		at := slices.IndexFunc(scopes, func(configured Scope) bool {
			return configured.Language == scope.Language && configured.Market == scope.Market
		})
		if at < 0 {
			at = slices.IndexFunc(scopes, func(configured Scope) bool { return configured.Language == scope.Language })
		}
		if at >= 0 {
			prefill[i] = scopes[at]
		}
	}
	return normalizedRequestScopes(kind, prefill)
}

func normalizedRequestScopes(kind string, scopes []Scope) ([]Scope, error) {
	for i := range scopes {
		scope, err := scopes[i].normalized(kind)
		if err != nil {
			return nil, err
		}
		scopes[i] = scope
	}
	return scopes, nil
}

func (s *Service) RequestCollection(ctx context.Context, owner uuid.UUID, provider string, input RequestSpec) (CollectionRequest, error) {
	keys, kinds, err := input.validate(provider)
	if err != nil {
		return CollectionRequest{}, err
	}
	id := uuid.NewV7()
	err = s.transaction(ctx, func(q *queries.Queries) error {
		if _, err := q.LockCollectionRequestOwner(ctx, owner); err != nil {
			return classify(err)
		}
		count, err := q.RecentCollectionRequestCount(ctx, owner)
		if err != nil {
			return err
		}
		if count >= 60 {
			return ErrRequestLimit
		}
		if input.Execution != ExecutionPrefill {
			for _, key := range keys {
				member, err := q.CollectionRequestMember(ctx, queries.CollectionRequestMemberParams{ProductSourceID: owner, CanonicalSourceKey: key})
				if err != nil {
					return err
				}
				if !member {
					return ErrInventoryMember
				}
			}
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		if err := q.NewCollectionRequest(ctx, queries.NewCollectionRequestParams{
			ID: id, ProductSourceID: owner, Execution: input.Execution, ExpiresAt: now.Add(requestLifetime),
		}); err != nil {
			return err
		}
		added := false
		for _, kind := range kinds {
			selected := kindSources(kind, keys)
			if len(selected) == 0 {
				continue
			}
			if err := createRequestRun(ctx, q, owner, provider, id, input, kind, selected, now); err != nil {
				return err
			}
			added = true
		}
		if !added {
			return fmt.Errorf("%w: no selected kind applies to the sources", ErrInvalid)
		}
		return nil
	})
	if err != nil {
		return CollectionRequest{}, err
	}
	return s.GetCollectionRequest(ctx, owner, provider, id)
}

func createRequestRun(ctx context.Context, q *queries.Queries, owner uuid.UUID, provider string, requestID uuid.UUID, input RequestSpec, kind string, keys []string, now time.Time) error {
	if err := q.LockCollectionWorkIdentity(ctx, kind); err != nil {
		return err
	}
	scopes, err := requestScopes(ctx, q, provider, kind, input)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(scopes)
	if err != nil {
		return err
	}
	execution := input.Execution
	start, end := now, now.Add(2*time.Hour)
	if kind == "steam.events" && input.History {
		// A background walk can use the request's full retention window.
		execution, end = ExecutionBackfill, now.Add(requestLifetime)
	}
	var slot *time.Time
	if kind == "steam.players" {
		start = now.UTC().Truncate(time.Hour)
		end = start.Add(time.Hour)
		slot = &start
	}
	run, err := q.CreateCollectionRun(ctx, queries.CreateCollectionRunParams{
		ID: uuid.NewV7(), Provider: provider, Kind: kind, Execution: execution, Scopes: encoded,
		WindowStart: start, WindowEnd: end, SlotAt: slot,
	})
	if err != nil {
		return err
	}
	if err := q.AddCollectionRequestRun(ctx, queries.AddCollectionRequestRunParams{RequestID: requestID, RunID: run.ID}); err != nil {
		return err
	}
	for _, key := range keys {
		if err := q.AddCollectionRequestSource(ctx, queries.AddCollectionRequestSourceParams{
			RunID: run.ID, CanonicalSourceKey: key, ProductSourceID: owner,
		}); err != nil {
			return err
		}
	}
	if execution == ExecutionBackfill {
		for i := range scopes {
			scopes[i].Window = eventHistoryStart()
		}
	}
	workCount, err := insertWork(ctx, q, run, keys, scopes)
	if err != nil {
		return err
	}
	if err := shareWork(ctx, q, run.ID, input.Refresh || execution == ExecutionBackfill, true); err != nil {
		return err
	}
	if err := q.StartCollectionRun(ctx, queries.StartCollectionRunParams{
		ID: run.ID, SourceCount: int64(len(keys)), WorkCount: workCount,
	}); err != nil {
		return err
	}
	return q.FinishCollectionRun(ctx, run.ID)
}

func shareWork(ctx context.Context, q *queries.Queries, runID uuid.UUID, refresh, prioritize bool) error {
	if err := q.MatchCollectionRequestWork(ctx, queries.MatchCollectionRequestWorkParams{RunID: runID, Refresh: refresh}); err != nil {
		return err
	}
	if err := q.AddSharedWorkOwners(ctx, runID); err != nil {
		return err
	}
	if prioritize {
		return q.PrioritizeRequestedWork(ctx, runID)
	}
	return nil
}

func (s *Service) GetCollectionRequest(ctx context.Context, owner uuid.UUID, providerName string, id uuid.UUID) (CollectionRequest, error) {
	req, err := s.q.ProductCollectionRequest(ctx, queries.ProductCollectionRequestParams{ID: id, ProductSourceID: owner})
	if err != nil {
		return CollectionRequest{}, classify(err)
	}
	items, err := s.q.ProductCollectionRequestItems(ctx, id)
	if err != nil {
		return CollectionRequest{}, err
	}
	out := CollectionRequest{ID: id, Provider: providerName, Execution: req.Execution, ExpiresAt: req.ExpiresAt, Items: make([]RequestWork, 0, len(items))}
	routes := make(map[queries.CollectionRouteStatusParams]string)
	for _, item := range items {
		work := RequestWork{RunID: item.RunID, SourceKey: item.CanonicalSourceKey, Kind: item.Kind, State: item.State,
			Reason: item.Reason, Reused: item.Reused, StartedAt: item.StartedAt, EndedAt: item.FinishedAt,
			Worker: item.Worker, EgressGroup: item.EgressGroup, ActualRegion: item.ActualRegion, ActualSet: item.ActualSet,
			FailureStage: item.FailureStage, Redispatched: item.Redispatched}
		if err := json.Unmarshal(item.Scope, &work.Scope); err != nil {
			return CollectionRequest{}, err
		}
		work.Scope.Window = provider.EventWindow{}
		if providerName == "steam" && work.State == "pending" {
			work.Scope.EgressRegion, work.Scope.EgressSet = "", "INTL"
		}
		if work.State == "pending" && work.Reason != "retry_delay" {
			check := queries.CollectionRouteStatusParams{RequestClass: provider.Class(work.Kind), RequestCount: int32(provider.MaxRequestsForKind(work.Kind)), Region: work.Scope.EgressRegion, EgressSet: work.Scope.EgressSet}
			wait, known := routes[check]
			if !known {
				var err error
				wait, err = s.q.CollectionRouteStatus(ctx, check)
				if err != nil {
					return CollectionRequest{}, err
				}
				routes[check] = wait
			}
			if wait != "" {
				work.State, work.Reason = "waiting_budget_or_node", wait
			} else if work.Reason == "waiting_budget_or_node" {
				work.Reason = ""
			}
		}
		out.Items = append(out.Items, work)
	}
	out.State = requestState(out.Items)
	return out, nil
}

func requestState(items []RequestWork) string {
	var completed, partial, running, waiting, pending, expired int
	for _, item := range items {
		switch item.State {
		case "completed":
			completed++
		case "partial":
			partial++
		case "leased":
			running++
		case "waiting_budget_or_node":
			waiting++
		case "pending":
			pending++
		case "expired":
			expired++
		}
	}
	switch {
	case running > 0:
		return "running"
	case waiting > 0:
		return "waiting_budget_or_node"
	case pending > 0:
		return "pending"
	case completed == len(items) && len(items) > 0:
		return "completed"
	case completed+partial > 0:
		return "partial"
	case expired == len(items) && expired > 0:
		return "expired"
	default:
		return "failed"
	}
}

func (s *Service) Prefill(ctx context.Context, owner uuid.UUID, provider string, id uuid.UUID, source string) ([]PrefillResult, error) {
	request, err := s.q.ProductCollectionRequest(ctx, queries.ProductCollectionRequestParams{ID: id, ProductSourceID: owner})
	if err != nil {
		return nil, classify(err)
	}
	if request.Execution != ExecutionPrefill {
		return nil, ErrNotFound
	}
	key, err := requestSource(provider, source)
	if err != nil {
		return nil, err
	}
	rows, err := s.q.CollectionPrefillResults(ctx, queries.CollectionPrefillResultsParams{RequestID: id, SourceKey: key})
	if err != nil {
		return nil, err
	}
	out := make([]PrefillResult, 0, len(rows))
	for _, row := range rows {
		out = append(out, PrefillResult{Section: row.Section, Condition: row.ConditionKey, ObservedAt: row.ObservedAt, Data: row.Data})
	}
	return out, nil
}

// EventHistory exposes coverage for a registered product source only.
func (s *Service) EventHistory(ctx context.Context, owner uuid.UUID, key string) (map[string]string, error) {
	member, err := s.q.CollectionRequestMember(ctx, queries.CollectionRequestMemberParams{ProductSourceID: owner, CanonicalSourceKey: key})
	if err != nil {
		return nil, err
	}
	if !member {
		return nil, ErrNotFound
	}
	rows, err := s.q.SteamProgressStatus(ctx, key)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	for _, row := range rows {
		switch {
		case row.Active:
			states[row.Language] = "running"
		case row.Unfinished:
			states[row.Language] = "interrupted"
		case row.Complete:
			states[row.Language] = "complete"
		}
	}
	return states, nil
}
