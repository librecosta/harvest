package center

import (
	"errors"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

type sourceCoverage struct {
	Provider            string `json:"provider"`
	ActiveRegistrations int64  `json:"active_registrations"`
	MemberCount         int64  `json:"member_count"`
	DistinctSourceCount int64  `json:"distinct_source_count"`
}

func (a *api) sourceCoverage(c fiber.Ctx) error {
	rows, err := v2queries.New(a.pool).ProductSourceCoverage(c.Context())
	coverage := make([]sourceCoverage, 0, len(rows))
	for _, row := range rows {
		coverage = append(coverage, sourceCoverage(row))
	}
	return reply(c, 200, coverage, err)
}

type workReason struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

type runRequests struct {
	Grants    int64 `json:"grants"`
	Used      int64 `json:"used"`
	Unused    int64 `json:"unused"`
	Unsettled int64 `json:"unsettled"`
}

type runRoute struct {
	WorkerID         string `json:"worker_id"`
	EgressGroup      string `json:"egress_group"`
	EgressSet        string `json:"egress_set"`
	Region           string `json:"region"`
	FailureStage     string `json:"failure_stage,omitempty"`
	ResultCode       string `json:"result_code,omitempty"`
	Reassigned       bool   `json:"reassigned"`
	RouteChanged     bool   `json:"route_changed"`
	AverageLatencyMs int64  `json:"average_latency_ms"`
	Count            int64  `json:"count"`
}

func (a *api) runDiagnostics(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	response := struct {
		RunID    uuid.UUID    `json:"run_id"`
		Reasons  []workReason `json:"reasons"`
		Requests runRequests  `json:"requests"`
		Routes   []runRoute   `json:"routes"`
	}{RunID: id, Reasons: []workReason{}, Routes: []runRoute{}}
	err = pgx.BeginTxFunc(c.Context(), a.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		ctx := c.Context()
		q := v2queries.New(tx)
		run, err := q.GetCollectionRun(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return collection.ErrNotFound
		} else if err != nil {
			return err
		}
		rows, err := q.CollectionRunReasons(ctx, v2queries.CollectionRunReasonsParams{RunID: id, RequestClass: collectors.Class(run.Kind)})
		if err != nil {
			return err
		}
		for _, row := range rows {
			response.Reasons = append(response.Reasons, workReason(row))
		}
		requests, err := q.CollectionRunRequests(ctx, id)
		if err != nil {
			return err
		}
		response.Requests = runRequests(requests)
		routes, err := q.RunRouteDiagnostics(ctx, id)
		for _, row := range routes {
			response.Routes = append(response.Routes, runRoute(row))
		}
		return err
	})
	return reply(c, 200, response, err)
}

func (a *api) networkStatus(c fiber.Ctx) error {
	status, err := a.network.Status(c.Context())
	return reply(c, 200, status, err)
}
