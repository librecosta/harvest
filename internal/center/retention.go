package center

import (
	"context"
	"log/slog"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/librecosta/harvest/internal/results"
)

func (a *api) retention(c fiber.Ctx) error {
	policy, err := a.results.Retention(c.Context())
	return reply(c, 200, policy, err)
}

func (a *api) updateRetention(c fiber.Ctx) error {
	var policy results.Retention
	if err := decodeInput(c, &policy); err != nil {
		return reply(c, 0, nil, err)
	}
	saved, err := a.results.SaveRetention(c.Context(), policy)
	return reply(c, 200, saved, err)
}

func (a *api) prune(ctx context.Context, logger *slog.Logger) {
	ticks := time.NewTicker(time.Minute)
	defer ticks.Stop()
	for {
		cycle, cancel := context.WithTimeout(ctx, 5*time.Second)
		removed, err := a.cleanup(cycle, time.Now())
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.Warn("Harvest V2 result cleanup failed")
		} else if removed != 0 {
			logger.Info("Harvest V2 result cleanup", "removed", removed)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks.C:
		}
	}
}

func (a *api) cleanup(ctx context.Context, now time.Time) (int, error) {
	policy, err := a.results.Retention(ctx)
	if err != nil {
		return 0, err
	}
	removed, err := a.results.PruneExpired(ctx, now, policy)
	if err != nil {
		return removed, err
	}
	workAge := time.Duration(policy.WorkDays) * 24 * time.Hour
	runAge := time.Duration(policy.RunDays) * 24 * time.Hour
	count, err := a.network.Prune(ctx, workAge)
	removed += count
	if err != nil {
		return removed, err
	}
	count, err = a.collection.Prune(ctx, now.Add(-workAge), now.Add(-runAge))
	return removed + count, err
}
