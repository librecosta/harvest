package center

import (
	json "encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/network"
	"github.com/librecosta/harvest/internal/registry"
	"github.com/librecosta/harvest/internal/results"
)

func errorResponse(c fiber.Ctx, status int, code string) error {
	return c.Status(status).JSON(struct {
		Error string `json:"error"`
	}{Error: code})
}

var errInput = errors.New("invalid request")

func reply(c fiber.Ctx, status int, value any, err error) error {
	switch {
	case err == nil && status == 204:
		return c.SendStatus(status)
	case err == nil:
		return c.Status(status).JSON(value)
	case errors.Is(err, errInput), errors.Is(err, registry.ErrInvalid), errors.Is(err, collection.ErrInvalid), errors.Is(err, results.ErrInvalid), errors.Is(err, network.ErrInvalid):
		return errorResponse(c, 400, "invalid_request")
	case errors.Is(err, results.ErrAccess):
		return errorResponse(c, 403, "forbidden")
	case errors.Is(err, registry.ErrConflict), errors.Is(err, collection.ErrConflict), errors.Is(err, results.ErrConflict), errors.Is(err, network.ErrConflict):
		return errorResponse(c, 409, "revision_or_identity_conflict")
	case errors.Is(err, results.ErrSnapshotRequired):
		var detail *results.SnapshotRequired
		if !errors.As(err, &detail) {
			return errorResponse(c, 410, "snapshot_required")
		}
		return c.Status(410).JSON(struct {
			Error           string `json:"error"`
			Reason          string `json:"reason"`
			RetainedThrough int64  `json:"retained_through"`
			CurrentPosition int64  `json:"current_position"`
		}{"snapshot_required", detail.Reason, detail.RetainedThrough, detail.CurrentPosition})
	case errors.Is(err, registry.ErrNotFound), errors.Is(err, collection.ErrNotFound), errors.Is(err, results.ErrContentMissing):
		return errorResponse(c, 404, "not_found")
	default:
		return errorResponse(c, 500, "internal_error")
	}
}

func decodeInput(c fiber.Ctx, target any) error {
	contentType, _, _ := strings.Cut(c.Get(fiber.HeaderContentType), ";")
	body := c.BodyRaw()
	if contentType != fiber.MIMEApplicationJSON || len(body) == 0 ||
		json.Unmarshal(body, target, json.RejectUnknownMembers(true)) != nil {
		return errInput
	}
	return nil
}

func (a *api) listSources(c fiber.Ctx) error {
	sources, err := a.registry.List(c.Context())
	return reply(c, 200, sources, err)
}

func (a *api) registerSource(c fiber.Ctx) error {
	var input registry.Registration
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	source, err := a.registry.Register(c.Context(), input)
	return reply(c, 201, source, err)
}

func (a *api) updateSource(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		registry.Update
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil || decodeInput(c, &input) != nil {
		return reply(c, 0, nil, errInput)
	}
	source, err := a.registry.Update(c.Context(), id, input.Revision, input.Update)
	return reply(c, 200, source, err)
}

func (a *api) revokeSource(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil || decodeInput(c, &input) != nil {
		return reply(c, 0, nil, errInput)
	}
	source, err := a.registry.Revoke(c.Context(), id, input.Revision)
	return reply(c, 200, source, err)
}

func (a *api) syncProvider(c fiber.Ctx) error {
	return reply(c, 204, nil, a.registry.SyncProvider(c.Context(), c.Params("provider")))
}

func (a *api) listPlans(c fiber.Ctx) error {
	plans, err := a.collection.ListPlans(c.Context())
	return reply(c, 200, plans, err)
}

func (a *api) createPlan(c fiber.Ctx) error {
	var input collection.PlanSpec
	if err := decodeInput(c, &input); err != nil {
		return reply(c, 0, nil, err)
	}
	plan, err := a.collection.SavePlan(c.Context(), uuid.Nil(), 0, input)
	return reply(c, 201, plan, err)
}

func (a *api) updatePlan(c fiber.Ctx) error {
	var input struct {
		Revision int64 `json:"revision"`
		collection.PlanSpec
	}
	id, err := uuid.Parse(c.Params("id"))
	if err != nil || decodeInput(c, &input) != nil {
		return reply(c, 0, nil, errInput)
	}
	plan, err := a.collection.SavePlan(c.Context(), id, input.Revision, input.PlanSpec)
	return reply(c, 200, plan, err)
}

func (a *api) runPlan(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	run, err := a.collection.RunNow(c.Context(), id)
	return reply(c, 202, run, err)
}

func (a *api) listRuns(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	runs, err := a.collection.ListRuns(c.Context(), id)
	return reply(c, 200, runs, err)
}

func (a *api) runHistory(c fiber.Ctx) error {
	limit, err := strconv.ParseInt(c.Query("limit", "20"), 10, 32)
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	history, err := a.collection.RunHistory(c.Context(), collection.RunHistoryFilter{
		Plan: c.Query("plan"), Kind: c.Query("kind"), Execution: c.Query("execution"), View: c.Query("view"),
		From: c.Query("from"), After: c.Query("after"), Limit: int32(limit),
	})
	return reply(c, 200, history, err)
}

func (a *api) getRun(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	run, err := a.collection.GetRun(c.Context(), id)
	return reply(c, 200, run, err)
}

func (a *api) resultSource(c fiber.Ctx) (uuid.UUID, error) {
	provider := c.Params("provider")
	if provider != "steam" && provider != "web" {
		return uuid.Nil(), results.ErrInvalid
	}
	name, _ := c.Locals(principalKey{}).(string)
	key, region, ok := strings.Cut(name, "/")
	if !ok {
		return uuid.Nil(), results.ErrAccess
	}
	source, err := v2queries.New(a.pool).ResolveResultSource(c.Context(), v2queries.ResolveResultSourceParams{
		ProductKey: key, Region: region, Provider: provider,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = results.ErrAccess
	}
	return source, err
}

func readPageLimit(c fiber.Ctx) (int32, error) {
	size, err := strconv.ParseInt(c.Query("limit", "10"), 10, 32)
	if err != nil {
		return 0, errInput
	}
	return int32(size), nil
}

func (a *api) snapshot(c fiber.Ctx) error {
	limit, err := readPageLimit(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	source, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	page, err := a.results.Snapshot(c.Context(), source, c.Params("provider"), c.Query("page"), limit)
	return reply(c, 200, page, err)
}

func (a *api) resultContent(c fiber.Ctx) error {
	source, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	content, err := a.results.RecoverContent(c.Context(), source, c.Params("provider"),
		c.Query("source_key"), c.Query("section"), c.Query("condition_key"), c.Query("content_hash"))
	return reply(c, 200, content, err)
}

func (a *api) incremental(c fiber.Ctx) error {
	limit, err := readPageLimit(c)

	if err != nil {
		return reply(c, 0, nil, errInput)
	}
	source, err := a.resultSource(c)
	if err != nil {
		return reply(c, 0, nil, err)
	}
	page, err := a.results.Incremental(c.Context(), source, c.Params("provider"), c.Query("after"), limit)
	return reply(c, 200, page, err)
}
