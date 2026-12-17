package collection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/provider"
	"github.com/librecosta/harvest/internal/results"
)

var ErrLeaseConflict = errors.New("work lease or submission conflicts")

type Receipt struct {
	WorkID          uuid.UUID `json:"work_id"`
	LeaseGeneration int64     `json:"lease_generation"`
	WorkState       string    `json:"work_state"`
	ResultState     string    `json:"result_state"`
	AcceptedAt      time.Time `json:"accepted_at"`
}

func receiptModel(row queries.HarvestV2WorkReceipt) Receipt {
	return Receipt{WorkID: row.WorkID, LeaseGeneration: row.LeaseGeneration, WorkState: row.WorkState,
		ResultState: row.ResultState, AcceptedAt: row.AcceptedAt}
}

// Submit fences the write and commits validated sections, Work progress and its receipt together.
// The caller supplies the effective egress region from its authenticated node assignment.
func (s *Service) Submit(ctx context.Context, worker, trustedRegion string, token LeaseToken, input provider.Result) (Receipt, error) {
	return s.SubmitReserved(ctx, worker, trustedRegion, "", token, input, nil)
}

// SubmitReserved settles network accounting inside the work and result commit.
func (s *Service) SubmitReserved(ctx context.Context, worker, trustedRegion, trustedGroup string, token LeaseToken, input provider.Result, settle func(pgx.Tx) error) (Receipt, error) {
	return s.submit(ctx, worker, trustedRegion, trustedGroup, token, input, nil, settle)
}

type RouteFeedback struct {
	GrantID                        uuid.UUID
	RequestWindowClosed            bool
	Used, RetryAfter, RetrySeconds int
	LatencyMillis                  int64
	FailureStage                   string
}

func (s *Service) SubmitRouted(ctx context.Context, worker, region, group string, token LeaseToken, input provider.Result, feedback RouteFeedback, settle func(pgx.Tx) error) (Receipt, error) {
	return s.submit(ctx, worker, region, group, token, input, &feedback, settle)
}

func (s *Service) submit(ctx context.Context, worker, trustedRegion, trustedGroup string, token LeaseToken, input provider.Result, feedback *RouteFeedback, settle func(pgx.Tx) error) (Receipt, error) {
	region := strings.ToUpper(trustedRegion)
	if worker == "" || len(worker) > 128 || !validRegion(region) || !strings.EqualFold(input.EgressRegion, region) ||
		token.ID == uuid.Nil() || token.LeaseID == uuid.Nil() || token.LeaseGeneration < 1 {
		return Receipt{}, ErrInvalid
	}
	input.EgressRegion = strings.ToLower(region)
	var receipt Receipt
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		row, err := q.LockWorkReceiptFence(ctx, token.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseConflict
		}
		if err != nil {
			return err
		}
		var scope Scope
		if err := json.Unmarshal(row.Scope, &scope); err != nil {
			return err
		}
		if feedback != nil && row.Provider == "steam" {
			scope.EgressRegion, scope.EgressSet = "", "INTL"
		}
		if scope.EgressRegion != "" && scope.EgressRegion != region {
			return ErrLeaseConflict
		}
		previous, err := q.GetWorkReceipt(ctx, queries.GetWorkReceiptParams{WorkID: token.ID, LeaseGeneration: token.LeaseGeneration})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		replay := err == nil
		if replay {
			if previous.LeaseID != token.LeaseID || previous.LeaseOwner != worker {
				return ErrLeaseConflict
			}
		} else if row.State != "leased" || !row.LeaseValid || row.LeaseID == nil || *row.LeaseID != token.LeaseID ||
			row.LeaseOwner == nil || *row.LeaseOwner != worker || row.LeaseGeneration != token.LeaseGeneration ||
			row.StartedAt == nil || row.LeaseUntil == nil {
			return ErrLeaseConflict
		}
		request := provider.Request{Provider: row.Provider, Kind: row.Kind, Key: row.CanonicalSourceKey, Scope: provider.Conditions(scope)}
		validated, err := provider.Normalize(request, input)
		if err != nil {
			if replay {
				return ErrLeaseConflict
			}
			return ErrInvalid
		}
		if !replay && !validObservations(row, validated) {
			return ErrInvalid
		}
		effects, digest, err := submission(request, validated, region)
		if err != nil {
			return err
		}
		if replay {
			if !bytes.Equal(previous.Digest, digest[:]) {
				return ErrLeaseConflict
			}
			receipt = receiptModel(previous)
			if settle != nil {
				return settle(tx)
			}
			return nil
		}
		workState, reason := terminalOutcome(validated)
		attempts, retrySeconds := int32(1), int32(0)
		if feedback != nil {
			attempts = 0
			if feedback.Used > 0 {
				attempts = 1
			}
			retryDelay, err := recordRouteFeedback(ctx, q, row, scope, trustedGroup, validated, *feedback)
			if err != nil {
				return err
			}
			if retryDelay > 0 {
				workState, retrySeconds = "pending", retryDelay
				if feedback.RequestWindowClosed {
					code := "request_budget_window_closed"
					reason = &code
				}
				if len(effects) != 0 {
					if err := q.MarkPriorCollectionPartial(ctx, token.ID); err != nil {
						return err
					}
				}
			} else if row.PriorPartial && workState == "failed" {
				workState = "partial"
			}
		}
		for i := range effects {
			effects[i].EgressGroup = trustedGroup
		}
		if err := results.Record(ctx, tx, row.Provider, effects); err != nil {
			return err
		}
		if row.Kind == provider.SteamEvents && workState != "pending" {
			problem, err := advanceEvents(ctx, q, row, scope, validated)
			if err != nil {
				return err
			}
			if problem != "" {
				workState, reason = "partial", &problem
			}
		}
		count, err := q.CompleteCollectionWork(ctx, queries.CompleteCollectionWorkParams{ID: token.ID, LeaseID: token.LeaseID,
			LeaseOwner: worker, LeaseGeneration: token.LeaseGeneration, NextState: workState, Reason: reason,
			Attempts: attempts, RetrySeconds: retrySeconds})
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrLeaseConflict
		}
		created, err := q.SaveWorkReceipt(ctx, queries.SaveWorkReceiptParams{WorkID: token.ID, LeaseID: token.LeaseID,
			LeaseOwner: worker, LeaseGeneration: token.LeaseGeneration, Digest: digest[:], WorkState: workState, ResultState: validated.State})
		if err != nil {
			return err
		}
		receipt = receiptModel(created)
		if settle != nil {
			return settle(tx)
		}
		return nil
	})
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

func recordRouteFeedback(ctx context.Context, q *queries.Queries, row queries.LockWorkReceiptFenceRow,
	scope Scope, group string, result provider.Result, feedback RouteFeedback) (int32, error) {
	outcome := ""
	if feedback.Used > 0 {
		switch {
		case routeFailure(result.Code, feedback.FailureStage) && !feedback.RequestWindowClosed:
			outcome = "transport_failure"
		case result.State == "succeeded", result.Code == "source_missing", result.Code == "upstream_unavailable",
			result.Code == "resolver_servfail", result.Code == "upstream_throttled",
			result.Code == "upstream_unauthorized", result.Code == "upstream_forbidden",
			feedback.FailureStage == "response_body",
			slices.ContainsFunc(result.Sections, func(section provider.Section) bool { return section.Kind == "http" && section.State == "present" }):
			outcome = "reachable"
		}
	}
	if outcome != "" {
		err := q.RecordSourceRoute(ctx, queries.RecordSourceRouteParams{
			Provider: row.Provider, SourceKey: row.CanonicalSourceKey, Kind: row.Kind, Resolver: scope.Resolver,
			EgressGroup: group, Outcome: outcome, LatencyMillis: feedback.LatencyMillis,
		})
		if err != nil {
			return 0, err
		}
	}
	// A new grant must still match the original scope and fit the Work window.
	var retryDelay int32
	if feedback.Used > 0 && row.AttemptLimit != nil && result.State != "succeeded" &&
		(temporaryFailure(result.Code, feedback.FailureStage) || feedback.RequestWindowClosed && result.Code == "network_quota_deferred") {
		previous, err := q.CountWorkNetworkAttempts(ctx, queries.CountWorkNetworkAttemptsParams{WorkID: row.ID, Generation: row.LeaseGeneration})
		if err != nil {
			return 0, err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return 0, err
		}
		retryDelay = retryWithinWork(now, row.WindowEnd, previous+1, *row.AttemptLimit, feedback)
	}
	code := result.Code
	if feedback.RequestWindowClosed && result.State != "succeeded" {
		code = "request_budget_window_closed"
	}
	err := q.RecordNetworkRouteDiagnostic(ctx, queries.RecordNetworkRouteDiagnosticParams{
		ID: feedback.GrantID, FailureStage: feedback.FailureStage, ResultCode: code, Reassigned: retryDelay > 0,
	})
	return retryDelay, err
}

func retryWithinWork(now, end time.Time, attempts int64, limit int32, feedback RouteFeedback) int32 {
	delay := max(1, feedback.RetrySeconds, feedback.RetryAfter)
	if attempts >= int64(limit) || !end.After(now.Add((time.Duration(delay)+3)*time.Second)) {
		return 0
	}
	return int32(delay)
}

func temporaryFailure(code, stage string) bool {
	switch code {
	case "transport_error", "timeout", "proxy_unavailable", "resolver_unavailable",
		"request_window_closed", "body_timeout", "body_interrupted",
		"upstream_unavailable", "upstream_throttled", "resolver_servfail":
		return true
	case "incomplete", "robots_unavailable", "rdap_bootstrap_unavailable":
		return stage != ""
	default:
		return false
	}
}

func routeFailure(code, stage string) bool {
	switch stage {
	case "connection", "dns", "proxy_connect", "tls_handshake", "request_write", "response_headers":
		switch code {
		case "transport_error", "proxy_unavailable", "resolver_unavailable", "timeout", "incomplete",
			"robots_unavailable", "rdap_bootstrap_unavailable":
			return true
		}
	}
	return false
}

func terminalOutcome(result provider.Result) (state string, reason *string) {
	switch result.State {
	case "succeeded":
		if len(result.Sections) == 1 && result.Sections[0].Kind == "price" && result.Sections[0].State == "confirmed_empty" {
			return "completed", &result.Sections[0].Evidence
		}
		return "completed", nil
	case "partial":
		return "partial", &result.Code
	default:
		return "failed", &result.Code
	}
}

func validObservations(row queries.LockWorkReceiptFenceRow, result provider.Result) bool {
	start := maxTime(row.WindowStart, *row.StartedAt)
	end := *row.LeaseUntil
	if row.Kind == "steam.players" && row.WindowEnd.Before(end) {
		end = row.WindowEnd
	}
	for _, section := range result.Sections {
		if section.ObservedAt.Before(start) || !section.ObservedAt.Before(end) {
			return false
		}
	}
	return true
}

type semanticSection struct {
	Kind, Condition, State, Evidence, Hash string
	ObservedAt                             time.Time
	Partial                                bool
}

func submission(req provider.Request, result provider.Result, region string) ([]results.Effect, [32]byte, error) {
	identity := struct {
		Provider, Kind, Key, State, Code, Region string
		Sections                                 []semanticSection
	}{Provider: req.Provider, Kind: req.Kind, Key: req.Key, State: result.State, Code: result.Code, Region: region}
	sourceKey := req.Key
	if req.Kind == "web.rdap" {
		var err error
		sourceKey, err = egress.RegistrableDomain(req.Key)
		if err != nil {
			return nil, [32]byte{}, ErrInvalid
		}
	}
	effects := make([]results.Effect, 0, len(result.Sections))
	for _, section := range result.Sections {
		condition, err := resultCondition(req, section, region)
		if err != nil {
			return nil, [32]byte{}, err
		}
		partial := req.Provider == "steam" && provider.SteamSectionPartial(section)
		hash := section.SemanticHash
		if hash == "" && len(section.Data) != 0 {
			data := section.Data.Clone()
			if err := data.Canonicalize(); err != nil {
				return nil, [32]byte{}, ErrInvalid
			}
			sum := sha256.Sum256(data)
			hash = hex.EncodeToString(sum[:])
		}
		identity.Sections = append(identity.Sections, semanticSection{Kind: section.Kind, Condition: condition, State: section.State,
			Evidence: section.Evidence, Hash: hash, ObservedAt: section.ObservedAt, Partial: partial})
		// A filtered response can confirm a successful check without a quote.
		// Receipt identity includes the observation, but the last price must not be replaced or renewed.
		if req.Kind == "steam.price" && section.State == "confirmed_empty" {
			continue
		}
		if section.State != "present" && section.State != "confirmed_empty" {
			continue
		}
		if section.Data.Kind() != '{' && section.Data.Kind() != '[' || section.SemanticHash == "" {
			return nil, [32]byte{}, ErrInvalid
		}
		effect := results.Effect{SourceKey: sourceKey, Section: section.Kind, ConditionKey: condition,
			EgressRegion: region, Data: section.Data, SemanticHash: section.SemanticHash, ObservedAt: section.ObservedAt, Partial: partial,
			Confirm: confirmsFacts(req.Provider, section.Kind),
			Sample:  req.Provider == "steam" && section.Kind == "players" || req.Provider == "web" && section.Kind == "http"}
		effects = append(effects, effect)
	}
	slices.SortFunc(identity.Sections, func(a, b semanticSection) int {
		if order := strings.Compare(a.Kind, b.Kind); order != 0 {
			return order
		}
		return strings.Compare(a.Condition, b.Condition)
	})
	data, err := json.Marshal(identity)
	return effects, sha256.Sum256(data), err
}

func confirmsFacts(provider, section string) bool {
	switch provider {
	case "steam":
		// A manual recheck of unchanged sidebar URLs can confirm a new binding.
		return section == "price" || section == "details" || section == "rich_details" || section == "store_links"
	case "web":
		return section == "tls" || section == "dns" || section == "html"
	default:
		return false
	}
}

func resultCondition(req provider.Request, section provider.Section, region string) (string, error) {
	dimensions := make(map[string]string, len(section.Dimensions)+4)
	maps.Copy(dimensions, section.Dimensions)
	for key, value := range map[string]string{"language": req.Scope.Language, "market": req.Scope.Market, "resolver": req.Scope.Resolver} {
		if value != "" && (section.Kind != "tls" || key != "language") {
			dimensions[key] = value
		}
	}
	webObservation := section.Kind == "http" || section.Kind == "tls" || section.Kind == "dns"
	if req.Provider == "web" && (webObservation || req.Scope.EgressRegion != "" || req.Scope.EgressSet != "") ||
		req.Provider == "steam" && req.Scope.EgressRegion != "" && req.Kind != "steam.players" {
		dimensions["egress_region"] = region
	}
	data, err := json.Marshal(dimensions, json.Deterministic(true))
	return string(data), err
}
