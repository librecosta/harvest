package results

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/librecosta/harvest/internal/database/v2queries"
)

type Retention struct {
	Revision   int64 `json:"revision"`
	BufferDays int32 `json:"buffer_days"`
	RunDays    int32 `json:"run_days"`
	WorkDays   int32 `json:"work_days"`
	OrphanDays int32 `json:"orphan_days"`
}

var ErrConflict = errors.New("result retention revision conflicts")

func (s *Service) Retention(ctx context.Context) (Retention, error) {
	row, err := v2queries.New(s.pool).GetResultRetention(ctx)
	return Retention(row), err
}

func (s *Service) SaveRetention(ctx context.Context, policy Retention) (Retention, error) {
	if policy.Revision < 1 || policy.BufferDays < 1 || policy.BufferDays > 90 ||
		policy.WorkDays < 2 || policy.WorkDays > 90 || policy.RunDays < policy.WorkDays || policy.RunDays > 180 ||
		policy.OrphanDays < 2 || policy.OrphanDays > 180 {
		return Retention{}, ErrInvalid
	}
	row, err := v2queries.New(s.pool).SaveResultRetention(ctx, v2queries.SaveResultRetentionParams{
		Revision: policy.Revision, BufferDays: policy.BufferDays, RunDays: policy.RunDays,
		WorkDays: policy.WorkDays, OrphanDays: policy.OrphanDays,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Retention{}, ErrConflict
	}
	return Retention(row), err
}

func (s *Service) PruneExpired(ctx context.Context, now time.Time, policy Retention) (int, error) {
	cutoff := now.Add(-time.Duration(policy.BufferDays) * 24 * time.Hour)
	orphanCutoff := now.Add(-time.Duration(policy.OrphanDays) * 24 * time.Hour)
	total := 0
	for _, provider := range []string{"steam", "web"} {
		count, err := s.Prune(ctx, provider, cutoff)
		total += count
		if err != nil {
			return total, err
		}
		count, err = s.pruneOrphans(ctx, provider, orphanCutoff)
		total += count
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

func (s *Service) pruneOrphans(ctx context.Context, provider string, cutoff time.Time) (int, error) {
	var removed int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := v2queries.New(tx)
		if _, err := q.LockResultHead(ctx, provider); err != nil {
			return err
		}
		hashes, err := q.PruneOrphanedCurrentResults(ctx, v2queries.PruneOrphanedCurrentResultsParams{Provider: provider, Cutoff: cutoff})
		if err != nil || len(hashes) == 0 {
			return err
		}
		removed = len(hashes)
		return q.DeleteUnreferencedResultContent(ctx, v2queries.DeleteUnreferencedResultContentParams{Provider: provider, Hashes: hashes})
	})
	return removed, err
}
