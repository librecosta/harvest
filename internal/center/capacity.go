package center

import (
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"

	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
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
	class := provider.Class(run.Kind)
	perWork := int64(provider.MaxRequestsForKind(run.Kind))
	window := max(0, time.Until(run.WindowEnd))
	if perWork == 0 || run.WorkCount == run.CompletedCount+run.PartialCount+run.FailedCount+run.CancelledCount+run.ExpiredCount {
		var zero int64
		return reply(c, 200, runCapacityResponse{RequestClass: class, Remaining: window.Nanoseconds(),
			ProjectedTime: &zero, NominalTime: &zero, LimitingFactors: []string{}}, nil)
	}
	routes, err := queries.New(a.pool).RunCapacityRoutes(c.Context(), queries.RunCapacityRoutesParams{RunID: id, RequestClass: class, RequestCount: int32(perWork)})
	if err != nil {
		return reply(c, 0, nil, err)
	}
	groups := make(map[string]bool)
	var demand int64
	for _, route := range routes {
		demand += route.WorkCount * perWork
		for _, group := range route.Groups {
			groups[group] = true
		}
	}
	budget, err := a.network.EstimateRoutedRun(c.Context(), class, groups, demand, window)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	var constrained, unknown int64
	for _, route := range routes {
		unknown += route.UnknownCount
		switch len(route.Groups) {
		case 0:
			constrained += route.WorkCount * perWork
		case 1:
			// Bound each exclusive population separately. The aggregate forecast
			// still accounts for shared Worker slots and account budgets once.
			group, err := a.network.EstimateRoutedRun(c.Context(), class, map[string]bool{route.Groups[0]: true}, route.WorkCount*perWork, window)
			if err != nil {
				return reply(c, 0, nil, err)
			}
			constrained += max(0, route.WorkCount*perWork-group.WindowCapacity)
		}
	}
	if unknown > 0 {
		budget.LimitingFactors = append(budget.LimitingFactors, "source_route_unknown")
	}
	if constrained > 0 {
		budget.WindowCapacity = min(budget.WindowCapacity, max(0, demand-constrained))
		budget.Deficit = max(budget.Deficit, demand+budget.RetryReserve-budget.WindowCapacity)
		budget.ProjectedTime = nil
		budget.LimitingFactors = append(budget.LimitingFactors, "source_route_constraint")
	}
	return reply(c, 200, runCapacityResponse{
		RequestClass: budget.RequestClass, Demand: budget.Demand, RetryReserve: budget.RetryReserve,
		Remaining: budget.Remaining.Nanoseconds(), WindowCapacity: budget.WindowCapacity, Deficit: budget.Deficit,
		Estimated: budget.Estimated, ProjectedTime: (*int64)(budget.ProjectedTime), NominalTime: (*int64)(budget.NominalTime),
		LimitingFactors: budget.LimitingFactors,
	}, err)
}
