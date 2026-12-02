package center

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/network"
	"github.com/librecosta/harvest/internal/protocol"
)

const workLease = 150 * time.Second

func workerName(c fiber.Ctx) string {
	name, _ := c.Locals(principalKey{}).(string)
	return name
}

func workerInput(c fiber.Ctx, body any, version *int, boot *uuid.UUID) bool {
	return decodeInput(c, body) == nil && *version == protocol.Version && *boot != uuid.Nil()
}

func networkReply(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, network.ErrConflict):
		return errorResponse(c, 409, "worker_conflict")
	case errors.Is(err, network.ErrUnavailable):
		return errorResponse(c, 403, "worker_unavailable")
	case errors.Is(err, network.ErrInvalid):
		return errorResponse(c, 400, "invalid_request")
	default:
		return errorResponse(c, 503, "network_control_unavailable")
	}
}

func (a *api) heartbeat(c fiber.Ctx) error {
	var input protocol.HeartbeatRequest
	if !workerInput(c, &input, &input.Version, &input.BootID) || len(input.Leases) > protocol.MaxSlots || len(input.Paths) > egress.MaxPaths {
		return errorResponse(c, 400, "invalid_worker_protocol")
	}
	name := workerName(c)
	state, err := a.network.Heartbeat(c.Context(), name, input.BootID, input.Paths)
	if err != nil {
		return networkReply(c, err)
	}
	active := make(map[collection.LeaseToken]struct{}, len(state.Leases))
	for _, lease := range state.Leases {
		active[collection.LeaseToken{ID: lease.WorkID, LeaseID: lease.LeaseID, LeaseGeneration: lease.Generation}] = struct{}{}
	}
	out := protocol.HeartbeatResponse{Version: protocol.Version, AuthorizedUntil: state.AuthorizedUntil, Leases: []collection.LeaseToken{}}
	for _, lease := range input.Leases {
		if _, ok := active[lease]; !ok {
			continue
		}
		renewed, err := a.collection.Renew(c.Context(), name, []collection.LeaseToken{lease}, workLease)
		if err != nil {
			return reply(c, 0, nil, err)
		}
		if renewed == 1 {
			out.Leases = append(out.Leases, lease)
		}
	}
	return c.JSON(out)
}

type routeChoice struct {
	node   network.ReadyNode
	policy network.Policy
	kinds  []string
}

func choices(state network.Heartbeat, catalog bool) []routeChoice {
	var routes []routeChoice
	for _, node := range state.Nodes {
		for _, policy := range state.Policies {
			if policy.EgressGroup != node.EgressGroup {
				continue
			}
			kinds := collectors.KindsForClass(policy.Class)
			if !catalog {
				kinds = slices.DeleteFunc(kinds, func(kind string) bool { return kind == "steam.catalog" })
			}
			if len(kinds) != 0 {
				routes = append(routes, routeChoice{node: node, policy: policy, kinds: kinds})
			}
		}
	}
	return routes
}

func (a *api) claim(c fiber.Ctx) error {
	var input protocol.ClaimRequest
	if !workerInput(c, &input, &input.Version, &input.BootID) || input.Slots < 1 || input.Slots > protocol.MaxSlots {
		return errorResponse(c, 400, "invalid_worker_protocol")
	}
	name, ctx := workerName(c), c.Context()
	state, err := a.network.Current(ctx, name, input.BootID)
	if err != nil {
		return networkReply(c, err)
	}
	routes := choices(state, input.Catalog)
	slots := min(input.Slots, state.AvailableSlots, 8)
	out := protocol.ClaimResponse{Version: protocol.Version, Work: []protocol.Assignment{}, RetryAfterMillis: 1000}
	if slots <= 0 || len(routes) == 0 {
		return c.JSON(out)
	}
	start := int(a.routeTurn.Add(1) % uint64(len(routes)))
	// Rotate over the available classes and paths. ClaimReserved chooses
	// the aged/deadline-ordered Run for each eligible route transaction.
	for index, inactive := 0, 0; len(out.Work) < slots && inactive < len(routes) && index < 64; index++ {
		route := routes[(start+index)%len(routes)]
		var reservation network.Grant
		var selected uuid.UUID
		var assetPage jsontext.Value
		claimRoute := collection.ClaimRoute{Region: route.node.Region, Set: route.node.EgressSet, Group: route.node.EgressGroup, Class: route.policy.Class}
		work, err := a.collection.ClaimReserved(ctx, name, claimRoute, route.kinds, workLease, func(tx pgx.Tx, work collection.Work) error {
			selected = work.ID
			reused, err := a.collection.ReuseNetworkEvidence(ctx, tx, name, route.node.Region, route.node.EgressGroup, work)
			if err != nil || reused {
				return err
			}
			assetPage, err = a.collection.AssetPage(ctx, tx, work, route.node.EgressGroup, route.node.Region)
			if err != nil {
				return err
			}
			if work.Kind == "web.assets" {
				work.Params = nil
			}
			request := collectors.Request{Provider: work.Provider, Kind: work.Kind, Key: work.CanonicalSourceKey, Scope: collectors.Scope(work.Scope), Params: work.Params, AssetPage: assetPage}
			base := collectors.MaxRequests(request)
			if base < 1 {
				return network.ErrUnavailable
			}
			reservation, err = a.network.Reserve(ctx, tx, network.ReserveInput{
				ID: uuid.NewV7(), Worker: name, Boot: input.BootID, NodeID: route.node.ID,
				Class: route.policy.Class, Requests: base, Slots: 1, ExpiresAt: work.LeaseUntil,
				WorkID: work.ID, LeaseID: work.LeaseID, Generation: work.LeaseGeneration,
			})
			return err
		})
		if (errors.Is(err, network.ErrBudget) || errors.Is(err, network.ErrUnavailable)) && selected != uuid.Nil() {
			_ = a.collection.MarkBudgetWait(ctx, selected)
		}
		if errors.Is(err, network.ErrBudget) || errors.Is(err, network.ErrUnavailable) || err == nil && len(work) == 0 {
			inactive++
			continue
		}
		if err != nil {
			if len(out.Work) > 0 {
				// Earlier transactions committed. Return those grants even if
				// a later route changed or failed.
				break
			}
			return networkReply(c, err)
		}
		inactive = 0
		if reservation.ID != uuid.Nil() {
			work[0].AssetPage = assetPage
			if work[0].Kind == "web.assets" {
				work[0].Params = nil
			}
			out.Work = append(out.Work, assignment(work[0], reservation))
		}
	}
	return c.JSON(out)
}

func assignment(work collection.Work, grant network.Grant) protocol.Assignment {
	path := grant.Advertisement
	policy := grant.Policy
	return protocol.Assignment{
		Work: work, AllowanceID: grant.ID, Group: grant.EgressGroup, Class: grant.Class,
		Requests: grant.Requests, ValidFrom: grant.ReservedAt, ValidUntil: grant.ExpiresAt, RequestUntil: grant.RequestUntil,
		Network: egress.Plan{Profile: path.Profile, Mode: path.Mode, AllowDirect: path.Kind == egress.Direct, Paths: []egress.Advertisement{path}},
		Policy: protocol.Policy{
			Requests: int(policy.Requests), WindowSeconds: int(policy.WindowSeconds), Burst: int(policy.Burst),
			Concurrency: int(policy.Concurrency), TimeoutSeconds: int(policy.TimeoutSeconds),
			MaxAttempts: int(policy.MaxAttempts), RetrySeconds: int(policy.RetrySeconds), CooldownSeconds: int(policy.CooldownSeconds),
		},
	}
}

func (a *api) submit(c fiber.Ctx) error {
	var input protocol.ResultsRequest
	if !workerInput(c, &input, &input.Version, &input.BootID) || len(input.Results) < 1 || len(input.Results) > protocol.MaxResults {
		return errorResponse(c, 400, "invalid_worker_protocol")
	}
	out := protocol.ResultsResponse{Version: protocol.Version, Receipts: make([]protocol.Acknowledgement, 0, len(input.Results))}
	for _, submitted := range input.Results {
		err := a.submitOne(c, input.BootID, submitted)
		ack := protocol.Acknowledgement{WorkID: submitted.Lease.ID, Status: "accepted"}
		switch {
		case err == nil:
		case errors.Is(err, network.ErrConflict), errors.Is(err, collection.ErrLeaseConflict), errors.Is(err, network.ErrUnavailable):
			ack.Status = "conflict"
		case errors.Is(err, network.ErrInvalid), errors.Is(err, collection.ErrInvalid):
			ack.Status = "invalid"
		default:
			return errorResponse(c, 503, "result_commit_unavailable")
		}
		out.Receipts = append(out.Receipts, ack)
	}
	return c.JSON(out)
}

func (a *api) submitOne(c fiber.Ctx, boot uuid.UUID, submitted protocol.Submission) error {
	ctx, name := c.Context(), workerName(c)
	if submitted.Requests < 0 || submitted.RetryAfterSeconds < 0 || submitted.LatencyMillis < 0 ||
		submitted.Requests == 0 && (!submitted.RequestStarted.IsZero() || !submitted.RequestFinished.IsZero()) ||
		!submitted.RequestFinished.IsZero() && (submitted.RequestStarted.IsZero() || submitted.RequestFinished.Before(submitted.RequestStarted)) ||
		submitted.Deferred && (submitted.Requests != 0 || submitted.Result.State != "" || len(submitted.Result.Sections) != 0) {
		return network.ErrInvalid
	}
	switch submitted.FailureStage {
	case "":
	case "dns", "connection", "proxy_connect", "tls_handshake", "request_write", "response_headers", "response_body", "request_deadline":
		if submitted.Requests == 0 {
			return network.ErrInvalid
		}
	default:
		return network.ErrInvalid
	}
	var grant network.Grant
	err := pgx.BeginTxFunc(ctx, a.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		grant, err = a.network.AuthorizeGrant(ctx, tx, name, boot, submitted.AllowanceID)
		return err
	})
	if err != nil {
		return err
	}
	lease := submitted.Lease
	if lease.ID != grant.WorkID || lease.LeaseID != grant.LeaseID || lease.LeaseGeneration != grant.Generation {
		return collection.ErrLeaseConflict
	}
	if submitted.Requests > grant.Requests {
		return network.ErrInvalid
	}
	if !submitted.RequestStarted.IsZero() && !submitted.RequestStarted.Before(grant.RequestUntil) {
		return network.ErrInvalid
	}
	if submitted.Requests == 0 && !submitted.Deferred &&
		(submitted.RetryAfterSeconds != 0 || submitted.LatencyMillis != 0 ||
			!protocol.TerminalWithoutRequest(grant.Class, submitted.Result)) {
		return network.ErrInvalid
	}
	diagnostics, err := json.Marshal(submissionDiagnostic(submitted))
	if err != nil {
		return network.ErrInvalid
	}
	settle := func(tx pgx.Tx) error {
		_, err := a.network.Settle(ctx, tx, network.SettleInput{
			ID: grant.ID, Worker: name, Boot: boot, Used: submitted.Requests, Unused: grant.Requests - submitted.Requests,
			RetryAfterSeconds: submitted.RetryAfterSeconds, LatencyMillis: submitted.LatencyMillis, Diagnostics: diagnostics,
		})
		return err
	}
	if submitted.Deferred {
		return pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
			if err := a.collection.DeferWork(ctx, tx, name, lease, submitted.RequestWindowClosed); err != nil {
				return err
			}
			if submitted.RequestWindowClosed {
				if err := v2queries.New(tx).RecordNetworkRouteDiagnostic(ctx, v2queries.RecordNetworkRouteDiagnosticParams{
					ID: grant.ID, ResultCode: "request_budget_window_closed", Reassigned: true,
				}); err != nil {
					return err
				}
			}
			return settle(tx)
		})
	}
	if !strings.EqualFold(grant.Region, submitted.Result.EgressRegion) || !observedWithinGrant(submitted.Result, grant) {
		return network.ErrInvalid
	}
	_, err = a.collection.SubmitRouted(ctx, name, grant.Region, grant.EgressGroup, lease, submitted.Result, collection.RouteFeedback{
		GrantID: grant.ID, Used: submitted.Requests, RetryAfter: submitted.RetryAfterSeconds, RetrySeconds: grant.Policy.RetrySeconds,
		LatencyMillis: submitted.LatencyMillis, FailureStage: submitted.FailureStage, RequestWindowClosed: submitted.RequestWindowClosed,
	}, settle)
	return err
}

func observedWithinGrant(result collectors.Result, grant network.Grant) bool {
	for _, section := range result.Sections {
		if section.ObservedAt.Before(grant.ReservedAt) || !section.ObservedAt.Before(grant.ExpiresAt) {
			return false
		}
	}
	return true
}
