package collection

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

// Tick closes expired windows, advances due plans, and prepares new Runs. It can be retried after a restart.
func (s *Service) Tick(ctx context.Context) error {
	if err := s.q.ExhaustExpiredRouteAttempts(ctx); err != nil {
		return err
	}
	if err := s.q.CancelRevokedCollectionWork(ctx); err != nil {
		return err
	}
	if err := s.q.ResolveSharedCollectionWork(ctx); err != nil {
		return err
	}
	ids, err := s.q.NextCollectionSweep(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := s.sweep(ctx, id); err != nil {
			return err
		}
	}
	for range 16 {
		due, err := s.scheduleDue(ctx)
		if err != nil {
			return err
		}
		if !due {
			break
		}
	}
	runs, err := s.q.PreparingCollectionRuns(ctx)
	if err != nil {
		return err
	}
	synced := make(map[string]bool)
	for _, run := range runs {
		if run.Kind != steamCatalogKind && s.sync != nil && !synced[run.Provider] {
			// Registration sync persists failures and retains the last complete inventory.
			_ = s.sync(ctx, run.Provider)
			if err := ctx.Err(); err != nil {
				return err
			}
			synced[run.Provider] = true
		}
		if err := s.materialize(ctx, run.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) sweep(ctx context.Context, id uuid.UUID) error {
	return s.transaction(ctx, func(q *v2queries.Queries) error {
		run, err := q.LockCollectionRun(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && run.State == "finished" {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		if !now.Before(run.WindowEnd) {
			if err := q.ExpireCollectionWork(ctx, id); err != nil {
				return err
			}
		}
		return q.FinishCollectionRun(ctx, id)
	})
}

func (s *Service) materialize(ctx context.Context, id uuid.UUID) error {
	return s.transaction(ctx, func(q *v2queries.Queries) error {
		run, err := q.LockCollectionRun(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && run.State != "preparing" {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		if !now.Before(run.WindowEnd) {
			return q.FinishCollectionRun(ctx, id)
		}
		var scopes []Scope
		if err := json.Unmarshal(run.Scopes, &scopes); err != nil {
			return err
		}
		if run.Kind == steamCatalogKind {
			return startCatalogRun(ctx, q, id, scopes)
		}
		if err := q.FreezeCollectionSources(ctx, v2queries.FreezeCollectionSourcesParams{RunID: id, Provider: run.Provider, Kind: run.Kind}); err != nil {
			return err
		}
		if err := q.LockCollectionWorkIdentity(ctx, run.Kind); err != nil {
			return err
		}
		var last string
		var sources int64
		for {
			page, err := q.CollectionSourcePage(ctx, v2queries.CollectionSourcePageParams{RunID: id, CanonicalSourceKey: last})
			if err != nil {
				return err
			}
			if len(page) == 0 {
				break
			}
			if err := insertWork(ctx, q, run, page, scopes); err != nil {
				return err
			}
			sources += int64(len(page))
			last = page[len(page)-1]
		}
		if err := shareWork(ctx, q, id, false, false); err != nil {
			return err
		}
		if err := q.StartCollectionRun(ctx, v2queries.StartCollectionRunParams{ID: id, SourceCount: sources, WorkCount: sources * int64(len(scopes))}); err != nil {
			return err
		}
		if sources == 0 {
			return q.FinishCollectionRun(ctx, id)
		}
		return nil
	})
}

type workInput struct {
	ID        uuid.UUID `json:"id"`
	SourceKey string    `json:"source_key"`
	ScopeKey  string    `json:"scope_key"`
	Scope     Scope     `json:"scope"`
}

func insertWork(ctx context.Context, q *v2queries.Queries, run v2queries.HarvestV2CollectionRun, keys []string, scopes []Scope) error {
	const batchSize = 256
	items := make([]string, 0, batchSize)
	for _, key := range keys {
		for _, scope := range scopes {
			input, err := json.Marshal(workInput{ID: uuid.NewV7(), SourceKey: key, ScopeKey: scope.key(), Scope: scope})
			if err != nil {
				return err
			}
			items = append(items, string(input))
			if len(items) == batchSize {
				if err := q.InsertCollectionWork(ctx, v2queries.InsertCollectionWorkParams{RunID: run.ID, PlanID: run.PlanID, Items: items}); err != nil {
					return err
				}
				items = items[:0]
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	return q.InsertCollectionWork(ctx, v2queries.InsertCollectionWorkParams{RunID: run.ID, PlanID: run.PlanID, Items: items})
}

const maxBatch = 64

func validLease(worker string, lease time.Duration) bool {
	return worker != "" && len(worker) <= 128 && lease >= time.Second && lease <= 5*time.Minute && lease%time.Second == 0
}

// Claim selects one Run for the batch and leases only work matching the authorized egress regions.
func (s *Service) Claim(ctx context.Context, worker string, egressRegions []string, limit int, lease time.Duration) ([]Work, error) {
	return s.claim(ctx, worker, egressRegions, []string{}, ClaimRoute{}, limit, lease, nil)
}

type ClaimRoute struct {
	Region, Set, Group, Class string
}

// ClaimReserved grants one unit of Work and reserves its network allowance in the same transaction.
func (s *Service) ClaimReserved(ctx context.Context, worker string, route ClaimRoute, kinds []string, lease time.Duration, reserve func(pgx.Tx, Work) error) ([]Work, error) {
	return s.claim(ctx, worker, []string{route.Region}, kinds, route, 1, lease, reserve)
}

func (s *Service) claim(ctx context.Context, worker string, egressRegions, kinds []string, route ClaimRoute, limit int, lease time.Duration, reserve func(pgx.Tx, Work) error) ([]Work, error) {
	if !validLease(worker, lease) || limit < 1 || limit > maxBatch || len(egressRegions) > maxBatch {
		return nil, ErrInvalid
	}
	regions := make([]string, len(egressRegions))
	for i, region := range egressRegions {
		regions[i] = strings.ToUpper(region)
		if !validRegion(regions[i]) {
			return nil, ErrInvalid
		}
	}
	work := make([]Work, 0, limit)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		run, err := q.PickCollectionRun(ctx, v2queries.PickCollectionRunParams{EgressRegions: regions, Kinds: kinds,
			RouteRegion: route.Region, RouteSet: route.Set, RouteGroup: route.Group, RouteClass: route.Class})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leaseID := uuid.NewV7()
		rows, err := q.ClaimCollectionWork(ctx, v2queries.ClaimCollectionWorkParams{RunID: run.ID, Take: int32(limit),
			EgressRegions: regions, LeaseOwner: worker, LeaseID: leaseID, LeaseSeconds: int32(lease / time.Second),
			RouteRegion: route.Region, RouteSet: route.Set, RouteGroup: route.Group, RouteClass: route.Class})
		if err != nil {
			return err
		}
		for _, row := range rows {
			item := Work{LeaseToken: LeaseToken{ID: row.ID, LeaseID: leaseID, LeaseGeneration: row.LeaseGeneration}, RunID: run.ID,
				Provider: run.Provider, Kind: run.Kind, CanonicalSourceKey: row.CanonicalSourceKey, WindowStart: run.WindowStart,
				WindowEnd: run.WindowEnd, LeaseUntil: *row.LeaseUntil, Params: row.Params}
			if err := json.Unmarshal(row.Scope, &item.Scope); err != nil {
				return err
			}
			if route.Group != "" && run.Provider == "steam" {
				item.Scope.EgressRegion, item.Scope.EgressSet = "", "INTL"
			}
			if reserve != nil {
				if err := reserve(tx, item); err != nil {
					return err
				}
			}
			work = append(work, item)
		}
		if len(work) != 0 {
			return q.TouchCollectionClaim(ctx, run.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return work, nil
}

// Renew extends only current leases. Stale, expired or revoked leases do not contribute to the count.
func (s *Service) Renew(ctx context.Context, worker string, tokens []LeaseToken, lease time.Duration) (int, error) {
	if !validLease(worker, lease) || len(tokens) > maxBatch {
		return 0, ErrInvalid
	}
	for _, token := range tokens {
		if token.ID == uuid.Nil() || token.LeaseID == uuid.Nil() || token.LeaseGeneration < 1 {
			return 0, ErrInvalid
		}
	}
	renewed := 0
	for _, token := range tokens {
		_, err := s.q.RenewCollectionWork(ctx, v2queries.RenewCollectionWorkParams{ID: token.ID, LeaseOwner: worker,
			LeaseID: token.LeaseID, LeaseGeneration: token.LeaseGeneration, LeaseSeconds: int32(lease / time.Second)})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return renewed, err
		}
		renewed++
	}
	return renewed, nil
}

// DeferWork releases work without recording a network attempt. A replay after
// settlement may find the work already pending, expired, or leased again.
func (s *Service) DeferWork(ctx context.Context, tx pgx.Tx, worker string, token LeaseToken, windowClosed bool) error {
	reason := "waiting_budget_or_node"
	if windowClosed {
		reason = "request_budget_window_closed"
	}
	_, err := s.q.WithTx(tx).CompleteCollectionWork(ctx, v2queries.CompleteCollectionWorkParams{
		ID: token.ID, LeaseID: token.LeaseID, LeaseOwner: worker, LeaseGeneration: token.LeaseGeneration,
		NextState: "pending", RetrySeconds: 1, Attempts: 0, Reason: &reason,
	})
	return err
}

// ReuseNetworkEvidence completes HTTP and TLS work using compatible results already in
// its own window. It does not create a new observation or network attempt.
func (s *Service) ReuseNetworkEvidence(ctx context.Context, tx pgx.Tx, worker, region, group string, work Work) (bool, error) {
	if group == "" || work.Kind != "web.http" && work.Kind != "web.tls" {
		return false, nil
	}
	q := s.q.WithTx(tx)
	var current bool
	var err error
	var reason string
	if work.Kind == "web.http" {
		reason = "reused_current_http"
		current, err = q.EquivalentCurrentHTTP(ctx, v2queries.EquivalentCurrentHTTPParams{SourceKey: work.CanonicalSourceKey,
			RunID: work.RunID, Region: region, EgressGroup: group, Automatic: work.Scope.EgressRegion == "" && work.Scope.EgressSet == ""})
	} else {
		reason = "reused_current_tls"
		condition, marshalErr := json.Marshal(map[string]string{"egress_region": strings.ToUpper(region)})
		if marshalErr != nil {
			return false, marshalErr
		}
		current, err = q.EquivalentCurrentTLS(ctx, v2queries.EquivalentCurrentTLSParams{
			SourceKey: work.CanonicalSourceKey, ConditionKey: string(condition), EgressGroup: group,
			WindowStart: work.WindowStart, WindowEnd: work.WindowEnd,
		})
	}
	if err != nil || !current {
		return false, err
	}
	count, err := q.CompleteCollectionWork(ctx, v2queries.CompleteCollectionWorkParams{
		ID: work.ID, LeaseID: work.LeaseID, LeaseOwner: worker, LeaseGeneration: work.LeaseGeneration,
		NextState: "completed", Reason: &reason,
	})
	return count == 1, err
}

func (s *Service) MarkBudgetWait(ctx context.Context, work uuid.UUID) error {
	return s.q.MarkCollectionBudgetWait(ctx, work)
}

func (s *Service) AssetPage(ctx context.Context, tx pgx.Tx, work Work, group, region string) (jsontext.Value, error) {
	if work.Kind != "web.assets" || len(work.Params) == 0 {
		return nil, nil
	}
	data, err := s.q.WithTx(tx).CurrentCollectionAssetPage(ctx, v2queries.CurrentCollectionAssetPageParams{
		SourceKey: work.CanonicalSourceKey, EgressGroup: group, EgressRegion: region,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return data, err
}
