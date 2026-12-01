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
}

var ErrConflict = errors.New("result retention revision conflicts")

func (s *Service) Retention(ctx context.Context) (Retention, error) {
	row, err := v2queries.New(s.pool).GetResultRetention(ctx)
	return Retention{Revision: row.Revision, BufferDays: row.BufferDays}, err
}

func (s *Service) SaveRetention(ctx context.Context, policy Retention) (Retention, error) {
	if policy.Revision < 1 || policy.BufferDays < 1 || policy.BufferDays > 90 {
		return Retention{}, ErrInvalid
	}
	row, err := v2queries.New(s.pool).SaveResultRetention(ctx, v2queries.SaveResultRetentionParams{
		Revision: policy.Revision, BufferDays: policy.BufferDays,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Retention{}, ErrConflict
	}
	return Retention{Revision: row.Revision, BufferDays: row.BufferDays}, err
}

func (s *Service) PruneExpired(ctx context.Context, now time.Time) (int, error) {
	policy, err := s.Retention(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := now.Add(-time.Duration(policy.BufferDays) * 24 * time.Hour)
	total := 0
	for _, provider := range []string{"steam", "web"} {
		count, err := s.Prune(ctx, provider, cutoff)
		if err != nil {
			return total, err
		}
		total += count
	}
	return total, nil
}
