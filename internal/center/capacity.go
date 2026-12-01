package center

import (
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"

	"github.com/librecosta/harvest/internal/collectors"
)

type runCapacityResponse struct {
	RequestClass    string   `json:"request_class"`
	Demand          int64    `json:"demand"`
	RetryReserve    int64    `json:"retry_reserve"`
	Remaining       int64    `json:"remaining_ns"`
	WindowCapacity  int64    `json:"window_capacity"`
	Deficit         int64    `json:"deficit"`
	Estimated       bool     `json:"uses_fallback_latency"`
	ProjectedTime   *int64   `json:"projected_time_ns,omitempty"`
	NominalTime     *int64   `json:"nominal_time_ns,omitempty"`
	LimitingFactors []string `json:"limiting_factors"`
}

func (a *api) runCapacity(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	run, err := a.collection.GetRun(c.Context(), id)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	remaining := max(0, run.WorkCount-run.CompletedCount-run.PartialCount-run.FailedCount-run.CancelledCount-run.ExpiredCount)
	regions := make([]string, 0, len(run.Scopes))
	for _, scope := range run.Scopes {
		if scope.EgressRegion == "" {
			regions = nil
			break
		}
		regions = append(regions, scope.EgressRegion)
	}
	demand := remaining * int64(collectors.MaxRequestsForKind(run.Kind))
	budget, err := a.network.EstimateRun(c.Context(), collectors.Class(run.Kind), regions, demand, max(0, time.Until(run.WindowEnd)))
	return reply(c, 200, runCapacityResponse{
		RequestClass: budget.RequestClass, Demand: budget.Demand, RetryReserve: budget.RetryReserve,
		Remaining: budget.Remaining.Nanoseconds(), WindowCapacity: budget.WindowCapacity, Deficit: budget.Deficit,
		Estimated: budget.Estimated, ProjectedTime: (*int64)(budget.ProjectedTime), NominalTime: (*int64)(budget.NominalTime),
		LimitingFactors: budget.LimitingFactors,
	}, err)
}
