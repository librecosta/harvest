package collection

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

type Service struct {
	pool *pgxpool.Pool
	q    *v2queries.Queries
	sync func(context.Context, string) error
}

func New(pool *pgxpool.Pool, sync func(context.Context, string) error) *Service {
	return &Service{pool: pool, q: v2queries.New(pool), sync: sync}
}

func (s *Service) transaction(ctx context.Context, fn func(*v2queries.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(s.q.WithTx(tx)) })
}

func planModel(row v2queries.HarvestV2CollectionPlan) (Plan, error) {
	p := Plan{ID: row.ID, Revision: row.Revision, NextSlotAt: row.NextSlotAt, LastMissedAt: row.LastMissedAt, UpdatedAt: row.UpdatedAt}
	p.Provider, p.Kind, p.Enabled = row.Provider, row.Kind, row.Enabled
	err := errors.Join(json.Unmarshal(row.Schedule, &p.Schedule), json.Unmarshal(row.Scopes, &p.Scopes))
	return p, err
}

func runModel(row v2queries.HarvestV2CollectionRun) (Run, error) {
	r := Run{ID: row.ID, PlanID: row.PlanID, Provider: row.Provider, Kind: row.Kind, PlanRevision: row.PlanRevision,
		SlotAt: row.SlotAt, WindowStart: row.WindowStart, WindowEnd: row.WindowEnd, State: row.State, Result: row.Result,
		SourceCount: row.SourceCount, WorkCount: row.WorkCount, CompletedCount: row.CompletedCount, FailedCount: row.FailedCount,
		ExpiredCount: row.ExpiredCount, CancelledCount: row.CancelledCount, CreatedAt: row.CreatedAt,
		PreparedAt: row.PreparedAt, FinishedAt: row.FinishedAt}
	return r, json.Unmarshal(row.Scopes, &r.Scopes)
}

func classify(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrConflict
	}
	return err
}

// SavePlan creates a plan with a zero ID and revision, or edits an existing revision.
func (s *Service) SavePlan(ctx context.Context, id uuid.UUID, revision int64, input PlanSpec) (Plan, error) {
	spec, schedule, err := input.validate()
	if err != nil {
		return Plan{}, err
	}
	if id == uuid.Nil() && revision != 0 || id != uuid.Nil() && revision < 1 {
		return Plan{}, ErrInvalid
	}
	scheduleJSON, err := json.Marshal(spec.Schedule)
	if err != nil {
		return Plan{}, err
	}
	scopesJSON, err := json.Marshal(spec.Scopes)
	if err != nil {
		return Plan{}, err
	}
	var saved v2queries.HarvestV2CollectionPlan
	err = s.transaction(ctx, func(q *v2queries.Queries) error {
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		if id == uuid.Nil() {
			saved, err = q.CreateCollectionPlan(ctx, v2queries.CreateCollectionPlanParams{ID: uuid.NewV7(), Provider: spec.Provider,
				Kind: spec.Kind, Enabled: spec.Enabled, Schedule: scheduleJSON, Scopes: scopesJSON, NextSlotAt: schedule.next(now)})
			return classify(err)
		}
		current, err := q.LockCollectionPlan(ctx, id)
		if err != nil {
			return classify(err)
		}
		if current.Revision != revision || current.Provider != spec.Provider || current.Kind != spec.Kind {
			return ErrConflict
		}
		var existing ScheduleSpec
		if err := json.Unmarshal(current.Schedule, &existing); err != nil {
			return err
		}
		next := current.NextSlotAt
		if existing != spec.Schedule || !current.Enabled && spec.Enabled {
			next = schedule.next(now)
		}
		saved, err = q.UpdateCollectionPlan(ctx, v2queries.UpdateCollectionPlanParams{ID: id, Revision: revision,
			Enabled: spec.Enabled, Schedule: scheduleJSON, Scopes: scopesJSON, NextSlotAt: next})
		return classify(err)
	})
	if err != nil {
		return Plan{}, err
	}
	return planModel(saved)
}

func (s *Service) ListPlans(ctx context.Context) ([]Plan, error) {
	rows, err := s.q.ListCollectionPlans(ctx)
	if err != nil {
		return nil, err
	}
	plans := make([]Plan, 0, len(rows))
	for _, row := range rows {
		plan, err := planModel(row)
		if err != nil {
			return nil, err
		}
		plans = append(plans, plan)
	}
	return plans, nil
}

func (s *Service) GetRun(ctx context.Context, id uuid.UUID) (Run, error) {
	row, err := s.q.GetCollectionRun(ctx, id)
	if err != nil {
		return Run{}, classify(err)
	}
	return s.withProgress(ctx, row)
}

func (s *Service) ListRuns(ctx context.Context, planID uuid.UUID) ([]Run, error) {
	rows, err := s.q.ListCollectionRuns(ctx, planID)
	if err != nil {
		return nil, err
	}
	runs := make([]Run, 0, len(rows))
	for _, row := range rows {
		run, err := s.withProgress(ctx, row)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func (s *Service) withProgress(ctx context.Context, row v2queries.HarvestV2CollectionRun) (Run, error) {
	run, err := runModel(row)
	if err != nil || run.State != "running" {
		return run, err
	}
	progress, err := s.q.CollectionRunProgress(ctx, run.ID)
	if err != nil {
		return Run{}, err
	}
	run.CompletedCount, run.FailedCount = progress.Completed, progress.Failed
	run.ExpiredCount, run.CancelledCount = progress.Expired, progress.Cancelled
	return run, nil
}

func createRun(ctx context.Context, q *v2queries.Queries, plan v2queries.HarvestV2CollectionPlan, slot *time.Time, start, end time.Time) (v2queries.HarvestV2CollectionRun, error) {
	return q.CreateCollectionRun(ctx, v2queries.CreateCollectionRunParams{ID: uuid.NewV7(), PlanID: plan.ID, Provider: plan.Provider,
		Kind: plan.Kind, PlanRevision: plan.Revision, Scopes: plan.Scopes, SlotAt: slot, WindowStart: start, WindowEnd: end})
}

func planSchedule(plan v2queries.HarvestV2CollectionPlan) (schedule, error) {
	var spec ScheduleSpec
	if err := json.Unmarshal(plan.Schedule, &spec); err != nil {
		return schedule{}, err
	}
	return newSchedule(spec, plan.Kind)
}

func (s *Service) RunNow(ctx context.Context, planID uuid.UUID) (Run, error) {
	var run v2queries.HarvestV2CollectionRun
	err := s.transaction(ctx, func(q *v2queries.Queries) error {
		plan, err := q.LockCollectionPlan(ctx, planID)
		if err != nil {
			return classify(err)
		}
		run, err = q.ActiveCollectionRun(ctx, plan.ID)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		schedule, err := planSchedule(plan)
		if err != nil {
			return err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		start, end := now, schedule.next(now)
		var slot *time.Time
		if plan.Kind == "steam.players" {
			start = now.UTC().Truncate(time.Hour)
			end = start.Add(time.Hour)
			slot = &start
			run, err = q.CollectionRunAtSlot(ctx, v2queries.CollectionRunAtSlotParams{PlanID: plan.ID, SlotAt: slot})
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		} else {
			period := 25 * time.Hour
			if schedule.Type == FixedInterval {
				period = time.Duration(schedule.IntervalSeconds) * time.Second
			}
			if bound := now.Add(period); end.After(bound) {
				end = bound
			}
		}
		run, err = createRun(ctx, q, plan, slot, start, end)
		return err
	})
	if err != nil {
		return Run{}, err
	}
	return runModel(run)
}

func (s *Service) scheduleDue(ctx context.Context) (bool, error) {
	var due bool
	err := s.transaction(ctx, func(q *v2queries.Queries) error {
		plan, err := q.NextDueCollectionPlan(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		due = true
		schedule, err := planSchedule(plan)
		if err != nil {
			return err
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		slot := schedule.atOrBefore(now)
		next := schedule.next(now)
		if slot.IsZero() || slot.Before(plan.NextSlotAt) {
			return fmt.Errorf("invalid next slot for plan %v", plan.ID)
		}
		var missed *time.Time
		if slot.After(plan.NextSlotAt) {
			previous := schedule.atOrBefore(slot.Add(-time.Second))
			missed = &previous
		}
		current, err := q.ActiveCollectionRun(ctx, plan.ID)
		switch {
		case err == nil:
			if current.SlotAt == nil || !current.SlotAt.Equal(slot) {
				missed = &slot
			}
		case errors.Is(err, pgx.ErrNoRows):
			_, err = q.CollectionRunAtSlot(ctx, v2queries.CollectionRunAtSlotParams{PlanID: plan.ID, SlotAt: &slot})
			if errors.Is(err, pgx.ErrNoRows) {
				_, err = createRun(ctx, q, plan, &slot, slot, next)
			}
			if err != nil {
				return err
			}
		default:
			return err
		}
		return q.AdvanceCollectionPlan(ctx, v2queries.AdvanceCollectionPlanParams{ID: plan.ID, NextSlotAt: next, LastMissedAt: missed})
	})
	return due, err
}
