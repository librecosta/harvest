package collection

import (
	"context"
	"strings"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/provider"
)

type RunHistoryFilter struct {
	Plan, Kind, Execution, View, From, After string
	Limit                                    int32
}

type RunHistoryPage struct {
	Items    []Run  `json:"items"`
	NextPage string `json:"next_page,omitempty"`
}

func (s *Service) RunHistory(ctx context.Context, filter RunHistoryFilter) (RunHistoryPage, error) {
	params, err := filter.query()
	if err != nil {
		return RunHistoryPage{}, err
	}
	rows, err := s.q.ListRunHistory(ctx, params)
	if err != nil {
		return RunHistoryPage{}, err
	}
	result := RunHistoryPage{Items: make([]Run, 0, min(int(filter.Limit), len(rows)))}
	for i, row := range rows {
		if i == int(filter.Limit) {
			last := result.Items[i-1]
			result.NextPage = last.CreatedAt.UTC().Format(time.RFC3339Nano) + "~" + last.ID.String()
			break
		}
		run, err := runModel(row.HarvestV2CollectionRun)
		if err != nil {
			return RunHistoryPage{}, err
		}
		run.CompletedCount, run.PartialCount, run.FailedCount = row.Completed, row.Partial, row.Failed
		run.ExpiredCount, run.CancelledCount = row.Expired, row.Cancelled
		result.Items = append(result.Items, run)
	}
	return result, nil
}

func (filter RunHistoryFilter) query() (queries.ListRunHistoryParams, error) {
	q := queries.ListRunHistoryParams{View: filter.View}
	if filter.Limit < 1 || filter.Limit > 50 {
		return q, ErrInvalid
	}
	q.PageLimit = filter.Limit + 1
	switch filter.View {
	case "", "active", "attention":
	default:
		return q, ErrInvalid
	}
	switch filter.Plan {
	case "":
	case "on-demand":
		q.OnDemand = true
	default:
		id, err := uuid.Parse(filter.Plan)
		if err != nil || id == uuid.Nil() {
			return q, ErrInvalid
		}
		q.PlanID = &id
	}
	if filter.Kind != "" {
		if provider.Class(filter.Kind) == "" {
			return q, ErrInvalid
		}
		q.Kind = &filter.Kind
	}
	switch filter.Execution {
	case "":
	case ExecutionScheduled, ExecutionManual, ExecutionPrefill, ExecutionInitial, ExecutionBackfill:
		q.Execution = &filter.Execution
	default:
		return q, ErrInvalid
	}
	if filter.From != "" {
		from, err := time.Parse(time.RFC3339Nano, filter.From)
		if err != nil {
			return q, ErrInvalid
		}
		q.CreatedFrom = &from
	}
	if filter.After != "" {
		date, key, found := strings.Cut(filter.After, "~")
		at, timeErr := time.Parse(time.RFC3339Nano, date)
		id, idErr := uuid.Parse(key)
		if !found || timeErr != nil || idErr != nil || id == uuid.Nil() {
			return q, ErrInvalid
		}
		q.CursorTime, q.CursorID = &at, &id
	}
	return q, nil
}
