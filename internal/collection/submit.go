package collection

import (
	"bytes"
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
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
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

func receiptModel(row v2queries.HarvestV2WorkReceipt) Receipt {
	return Receipt{WorkID: row.WorkID, LeaseGeneration: row.LeaseGeneration, WorkState: row.WorkState,
		ResultState: row.ResultState, AcceptedAt: row.AcceptedAt}
}

// Submit fences the write and commits validated sections, Work progress and its receipt together.
// The caller supplies the effective egress region from its authenticated node assignment.
func (s *Service) Submit(ctx context.Context, worker, trustedRegion string, token LeaseToken, input collectors.Result) (Receipt, error) {
	return s.SubmitReserved(ctx, worker, trustedRegion, "", token, input, nil)
}

// SubmitReserved settles network accounting inside the work and result commit.
func (s *Service) SubmitReserved(ctx context.Context, worker, trustedRegion, trustedGroup string, token LeaseToken, input collectors.Result, settle func(pgx.Tx) error) (Receipt, error) {
	return s.submit(ctx, worker, trustedRegion, trustedGroup, token, input, nil, settle)
}

type RouteFeedback struct {
	GrantID                        uuid.UUID
	RequestWindowClosed            bool
	Used, RetryAfter, RetrySeconds int
	LatencyMillis                  int64
	FailureStage                   string
}

func (s *Service) SubmitRouted(ctx context.Context, worker, region, group string, token LeaseToken, input collectors.Result, feedback RouteFeedback, settle func(pgx.Tx) error) (Receipt, error) {
	return s.submit(ctx, worker, region, group, token, input, &feedback, settle)
}

func (s *Service) submit(ctx context.Context, worker, trustedRegion, trustedGroup string, token LeaseToken, input collectors.Result, feedback *RouteFeedback, settle func(pgx.Tx) error) (Receipt, error) {
	region := strings.ToUpper(trustedRegion)
	if worker == "" || len(worker) > 128 || !validRegion(region) || !strings.EqualFold(input.EgressRegion, region) ||
		token.ID == uuid.Nil() || token.LeaseID == uuid.Nil() || token.LeaseGeneration < 1 {
		return Receipt{}, ErrInvalid
	}
	input.EgressRegion = strings.ToLower(region)
	var receipt Receipt
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		// Catalog commits can enqueue another page. Use the Run-before-Work
		// lock order shared by claims and maintenance.
		if len(input.Sections) == 1 && input.Sections[0].Kind == "catalog" {
			if err := q.LockSteamCatalogRunForWork(ctx, token.ID); err != nil {
				return err
			}
		}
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
		previous, err := q.GetWorkReceipt(ctx, v2queries.GetWorkReceiptParams{WorkID: token.ID, LeaseGeneration: token.LeaseGeneration})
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
		request := collectors.Request{Provider: row.Provider, Kind: row.Kind, Key: row.CanonicalSourceKey, Scope: collectors.Scope(scope)}
		var catalogRun uuid.UUID
		if row.Kind == steamCatalogKind {
			workInput, err := q.GetSteamCatalogWorkInput(ctx, token.ID)
			if err != nil {
				return err
			}
			catalogRun, request.Params = workInput.RunID, workInput.Params
		}
		validated, err := collectors.Normalize(request, input)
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
			requeued, err := recordRouteFeedback(ctx, q, row, scope, trustedGroup, validated, *feedback)
			if err != nil {
				return err
			}
			if requeued {
				workState, retrySeconds = "pending", int32(max(1, feedback.RetrySeconds))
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
		if row.Kind == steamCatalogKind {
			if workState == "completed" {
				if err := recordCatalogPage(ctx, q, catalogRun, scope, request.Params, validated.Sections[0]); err != nil {
					return err
				}
			}
		} else {
			for i := range effects {
				effects[i].EgressGroup = trustedGroup
			}
			if err := results.Record(ctx, tx, row.Provider, effects); err != nil {
				return err
			}
		}
		count, err := q.CompleteCollectionWork(ctx, v2queries.CompleteCollectionWorkParams{ID: token.ID, LeaseID: token.LeaseID,
			LeaseOwner: worker, LeaseGeneration: token.LeaseGeneration, NextState: workState, Reason: reason,
			Attempts: attempts, RetrySeconds: retrySeconds})
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrLeaseConflict
		}
		created, err := q.SaveWorkReceipt(ctx, v2queries.SaveWorkReceiptParams{WorkID: token.ID, LeaseID: token.LeaseID,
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

func recordRouteFeedback(ctx context.Context, q *v2queries.Queries, row v2queries.LockWorkReceiptFenceRow,
	scope Scope, group string, result collectors.Result, feedback RouteFeedback) (bool, error) {
	outcome := ""
	retry := feedback.Used > 0 && feedback.RetryAfter == 0 && result.State != "succeeded" && transportFailure(result.Code, feedback.FailureStage)
	if retry && !feedback.RequestWindowClosed && result.Code != "request_window_closed" {
		outcome = "transport_failure"
	} else if feedback.Used > 0 && (result.State == "succeeded" || result.Code == "source_missing" ||
		slices.ContainsFunc(result.Sections, func(section collectors.Section) bool { return section.Kind == "http" && section.State == "present" })) {
		outcome = "reachable"
	}
	if outcome != "" {
		err := q.RecordSourceRoute(ctx, v2queries.RecordSourceRouteParams{
			Provider: row.Provider, SourceKey: row.CanonicalSourceKey, Kind: row.Kind, Resolver: scope.Resolver,
			EgressGroup: group, Outcome: outcome, LatencyMillis: feedback.LatencyMillis,
		})
		if err != nil {
			return false, err
		}
	}
	// The next claim and grant enforce the original region or egress set.
	retry = (retry || feedback.RequestWindowClosed && feedback.Used > 0 && feedback.RetryAfter == 0 && result.State != "succeeded") && row.AttemptLimit != nil
	if retry {
		previous, err := q.CountWorkNetworkAttempts(ctx, v2queries.CountWorkNetworkAttemptsParams{WorkID: row.ID, Generation: row.LeaseGeneration})
		if err != nil {
			return false, err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return false, err
		}
		retry = previous+1 < int64(*row.AttemptLimit) && row.WindowEnd.After(now.Add(time.Duration(max(1, feedback.RetrySeconds)+3)*time.Second))
	}
	code := result.Code
	if feedback.RequestWindowClosed && result.State != "succeeded" {
		code = "request_budget_window_closed"
	}
	err := q.RecordNetworkRouteDiagnostic(ctx, v2queries.RecordNetworkRouteDiagnosticParams{
		ID: feedback.GrantID, FailureStage: feedback.FailureStage, ResultCode: code, Reassigned: retry,
	})
	return retry, err
}

func transportFailure(code, stage string) bool {
	switch code {
	case "transport_error", "timeout", "proxy_unavailable", "resolver_unavailable", "request_window_closed", "body_timeout", "body_interrupted":
		return true
	case "incomplete":
		return stage == "response_body"
	case "upstream_unavailable", "robots_unavailable":
		return stage != ""
	default:
		return false
	}
}

func terminalOutcome(result collectors.Result) (state string, reason *string) {
	switch result.State {
	case "succeeded":
		return "completed", nil
	case "partial":
		return "partial", &result.Code
	default:
		return "failed", &result.Code
	}
}

func validObservations(row v2queries.LockWorkReceiptFenceRow, result collectors.Result) bool {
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

func submission(req collectors.Request, result collectors.Result, region string) ([]results.Effect, [32]byte, error) {
	identity := struct {
		Provider, Kind, Key, State, Code, Region string
		Sections                                 []semanticSection
	}{Provider: req.Provider, Kind: req.Kind, Key: req.Key, State: result.State, Code: result.Code, Region: region}
	effects := make([]results.Effect, 0, len(result.Sections))
	for _, section := range result.Sections {
		condition, err := resultCondition(req, section, region)
		if err != nil {
			return nil, [32]byte{}, err
		}
		partial, err := partialSection(req.Provider, section)
		if err != nil {
			return nil, [32]byte{}, err
		}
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
		if section.State != "present" && section.State != "confirmed_empty" {
			continue
		}
		if section.Data.Kind() != '{' && section.Data.Kind() != '[' || section.SemanticHash == "" {
			return nil, [32]byte{}, ErrInvalid
		}
		effect := results.Effect{SourceKey: req.Key, Section: section.Kind, ConditionKey: condition,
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
		return section == "price" || section == "details" || section == "rich_details"
	case "web":
		return section == "tls" || section == "dns" || section == "html"
	default:
		return false
	}
}

func resultCondition(req collectors.Request, section collectors.Section, region string) (string, error) {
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

func partialSection(provider string, section collectors.Section) (bool, error) {
	if provider != "steam" || section.State != "present" {
		return false, nil
	}
	switch section.Kind {
	case "assets", "events", "media", "rich_details":
		var coverage struct {
			Truncated jsontext.Value `json:"truncated"`
			Invalid   []string       `json:"invalid"`
		}
		if err := json.Unmarshal(section.Data, &coverage); err != nil {
			return false, ErrInvalid
		}
		if coverage.Truncated.Kind() == '[' {
			var fields []string
			if err := json.Unmarshal(coverage.Truncated, &fields); err != nil {
				return false, ErrInvalid
			}
			return len(fields) != 0 || len(coverage.Invalid) != 0, nil
		}
		return coverage.Truncated.Kind() == 't' || len(coverage.Invalid) != 0, nil
	default:
		return false, nil
	}
}
