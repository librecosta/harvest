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
		removed, err := a.results.PruneExpired(cycle, time.Now())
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
