package center

import (
	json "encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/protocol"
)

type sectionDiagnostic struct {
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Evidence string `json:"evidence,omitempty"`
}

type requestDiagnostic struct {
	StartedAt     time.Time           `json:"request_started_at,omitzero"`
	FinishedAt    time.Time           `json:"request_finished_at,omitzero"`
	WindowClosed  bool                `json:"request_window_closed,omitempty"`
	Status        int                 `json:"http_status,omitempty"`
	BodyState     string              `json:"body_state,omitempty"`
	BodyIssue     string              `json:"body_issue,omitempty"`
	MetadataScope string              `json:"metadata_scope,omitempty"`
	Sections      []sectionDiagnostic `json:"sections,omitempty"`
}

func submissionDiagnostic(in protocol.Submission) requestDiagnostic {
	value := requestDiagnostic{Status: in.HTTPStatus, StartedAt: in.RequestStarted, FinishedAt: in.RequestFinished, WindowClosed: in.RequestWindowClosed}
	for _, section := range in.Result.Sections[:min(16, len(in.Result.Sections))] {
		value.Sections = append(value.Sections, sectionDiagnostic{Kind: section.Kind, State: section.State, Evidence: section.Evidence})
		switch section.Kind {
		case "http":
			var data struct {
				Status    int    `json:"status"`
				BodyState string `json:"body_state"`
				BodyIssue string `json:"body_issue"`
			}
			if json.Unmarshal(section.Data, &data) == nil {
				value.Status, value.BodyState, value.BodyIssue = data.Status, data.BodyState, data.BodyIssue
			}
		case "html":
			var data struct {
				Scope string `json:"metadata_scope"`
			}
			if json.Unmarshal(section.Data, &data) == nil {
				value.MetadataScope = data.Scope
			}
		}
	}
	return value
}

type workGrantDiagnostic struct {
	requestDiagnostic
	ID           uuid.UUID  `json:"id"`
	Worker       string     `json:"worker_id"`
	Path         string     `json:"path_id,omitempty"`
	Region       string     `json:"region"`
	Group        string     `json:"egress_group"`
	Set          string     `json:"egress_set,omitempty"`
	ReservedAt   time.Time  `json:"reserved_at"`
	RequestUntil *time.Time `json:"request_until,omitempty"`
	ExpiresAt    time.Time  `json:"expires_at"`
	SettledAt    *time.Time `json:"settled_at,omitempty"`
	Requests     *int32     `json:"requests,omitempty"`
	Latency      *int64     `json:"latency_millis,omitempty"`
	Stage        string     `json:"failure_stage,omitempty"`
	Code         string     `json:"result_code,omitempty"`
	Reassigned   bool       `json:"reassigned,omitempty"`
	RouteChanged bool       `json:"route_changed,omitempty"`
}

type runWorkDiagnostic struct {
	ID         uuid.UUID             `json:"id"`
	Source     string                `json:"source_key"`
	Scope      collection.Scope      `json:"scope"`
	State      string                `json:"state"`
	Reason     string                `json:"reason,omitempty"`
	Attempts   int32                 `json:"attempts"`
	Limit      *int32                `json:"attempt_limit,omitempty"`
	StartedAt  *time.Time            `json:"started_at,omitempty"`
	FinishedAt *time.Time            `json:"finished_at,omitempty"`
	Shared     bool                  `json:"shared,omitempty"`
	Grants     []workGrantDiagnostic `json:"grants"`
}

func (a *api) runWork(c fiber.Ctx) error {
	id, idErr := uuid.Parse(c.Params("id"))
	after, afterErr := uuid.Parse(c.Query("after", uuid.Nil().String()))
	search := strings.TrimSpace(c.Query("source"))
	limit, limitErr := strconv.ParseInt(c.Query("limit", "20"), 10, 32)
	issues, issuesErr := strconv.ParseBool(c.Query("issues", "false"))
	if idErr != nil || afterErr != nil || limitErr != nil || issuesErr != nil || len(search) > 256 || limit < 1 || limit > 25 {
		return reply(c, 0, nil, errInput)
	}
	page := struct {
		Items []runWorkDiagnostic `json:"items"`
		Next  string              `json:"next_page,omitempty"`
	}{Items: []runWorkDiagnostic{}}
	ctx := c.Context()
	err := pgx.BeginTxFunc(ctx, a.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := queries.New(tx)
		if _, err := q.GetCollectionRun(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return collection.ErrNotFound
		} else if err != nil {
			return err
		}
		rows, err := q.ListRunWorkDiagnostics(ctx, queries.ListRunWorkDiagnosticsParams{
			RunID: id, AfterID: after, SourceSearch: search, IssuesOnly: issues, PageLimit: int32(limit + 1),
		})
		if err != nil {
			return err
		}
		if len(rows) > int(limit) {
			rows = rows[:limit]
			page.Next = rows[len(rows)-1].ID.String()
		}
		ids := make([]uuid.UUID, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ExecutedID)
		}
		grants, err := q.ListRunWorkGrantDiagnostics(ctx, ids)
		if err != nil {
			return err
		}
		byWork := make(map[uuid.UUID][]workGrantDiagnostic)
		last := make(map[uuid.UUID]queries.ListRunWorkGrantDiagnosticsRow)
		for _, row := range grants {
			var diag requestDiagnostic
			if err := json.Unmarshal(row.Diagnostics, &diag); err != nil {
				return err
			}
			prev, seen := last[row.WorkID]
			if row.Used == nil || *row.Used > 0 {
				last[row.WorkID] = row
			}
			byWork[row.WorkID] = append(byWork[row.WorkID], workGrantDiagnostic{
				requestDiagnostic: diag, ID: row.ID, Worker: row.WorkerID, Group: row.EgressGroup,
				Region: row.Region, Set: row.EgressSet, Path: row.PathID, ReservedAt: row.ReservedAt,
				RequestUntil: row.RequestUntil, ExpiresAt: row.ExpiresAt, SettledAt: row.SettledAt, Requests: row.Used,
				Latency: row.LatencyMillis, Stage: row.FailureStage, Code: row.ResultCode, Reassigned: row.Reassigned,
				RouteChanged: seen && (row.Used == nil || *row.Used > 0) && (prev.WorkerID != row.WorkerID || prev.NodeID != row.NodeID),
			})
		}
		for _, row := range rows {
			item := runWorkDiagnostic{ID: row.ID, Source: row.CanonicalSourceKey, State: row.State, Reason: row.Reason,
				Attempts: row.Attempts, Limit: row.AttemptLimit, StartedAt: row.StartedAt, FinishedAt: row.FinishedAt,
				Shared: row.ID != row.ExecutedID, Grants: byWork[row.ExecutedID]}
			if item.Grants == nil {
				item.Grants = []workGrantDiagnostic{}
			}
			if err := json.Unmarshal(row.Scope, &item.Scope); err != nil {
				return err
			}
			page.Items = append(page.Items, item)
		}
		return nil
	})
	return reply(c, 200, page, err)
}
