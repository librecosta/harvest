package worker

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/protocol"
)

type usageTotals struct {
	mu           sync.Mutex
	requests     int
	cooldown     time.Duration
	latency      time.Duration
	failureStage string
	started      time.Time
	finished     time.Time
	windowClosed bool
}

func (u *usageTotals) available(limit int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.requests < limit && u.cooldown == 0
}

func (u *usageTotals) countIfAvailable(limit int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.requests >= limit || u.cooldown > 0 {
		return false
	}
	u.requests++
	if u.started.IsZero() {
		u.started = time.Now().UTC()
	}
	return true
}

func (u *usageTotals) complete(policy protocol.Policy, usage collectors.Usage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.latency += usage.Latency
	u.finished = time.Now().UTC()
	if usage.FailureStage != "" {
		u.failureStage = usage.FailureStage
	}
	u.cooldown = max(u.cooldown, usageCooldown(policy, usage))
}

func (u *usageTotals) submission(a protocol.Assignment, result collectors.Result) protocol.Submission {
	u.mu.Lock()
	defer u.mu.Unlock()
	retry := int(u.cooldown / time.Second)
	if u.cooldown%time.Second != 0 {
		retry++
	}
	retry = min(retry, math.MaxInt32)
	var latency int64
	deferred := u.requests == 0 && !protocol.TerminalWithoutRequest(a.Class, result)
	if u.requests > 0 {
		latency = min((u.latency / time.Duration(u.requests)).Milliseconds(), int64(a.Policy.TimeoutSeconds)*1000)
	} else if deferred {
		result = collectors.Result{}
	}
	return protocol.Submission{Lease: a.Work.LeaseToken, AllowanceID: a.AllowanceID,
		Result: result, Requests: u.requests, RetryAfterSeconds: retry, LatencyMillis: latency, FailureStage: u.failureStage, Deferred: deferred,
		RequestStarted: u.started, RequestFinished: u.finished, RequestWindowClosed: u.windowClosed}
}

func (u *usageTotals) markWindowClosed() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.windowClosed = true
}

func (u *usageTotals) markExecutionDeadline(result *collectors.Result) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.requests == 0 {
		return
	}
	switch result.Code {
	case "timeout", "body_timeout", "request_window_closed":
		result.Code, u.failureStage = "request_window_closed", "request_deadline"
	}
}

func (r *runtime) collect(ctx context.Context, req collectors.Request, a protocol.Assignment) (protocol.Submission, bool) {
	want := a.Network.Paths[0]
	sample := r.pool.Advertise(int32(r.cfg.Concurrency))
	p := slices.IndexFunc(sample, func(path egress.Advertisement) bool {
		return want.ID == path.ID && want.Profile == path.Profile && want.Mode == path.Mode && want.Kind == path.Kind &&
			strings.EqualFold(want.Region, path.Region) && (path.State == "healthy" || path.State == "degraded")
	})
	usage := &usageTotals{}
	if p < 0 || !r.ready() {
		return usage.submission(a, collectors.Result{}), ctx.Err() == nil
	}
	resource := rateKey{a.Group, a.Class}
	startUntil := a.RequestUntil.Add(-authorizationMargin)
	// Send the actual local path's diagnostic metadata and canonical region to the transport.
	a.Network.Paths = []egress.Advertisement{sample[p]}
	options := collectors.NetworkOptions{
		Plan: a.Network, RequestTimeout: time.Duration(a.Policy.TimeoutSeconds) * time.Second, CatalogKey: r.cfg.SteamCatalogKey,
		Admit: func(ctx context.Context, trip collectors.RoundTrip) (func(collectors.Usage), error) {
			if ctx.Err() != nil || !r.ready() || !usage.available(a.Requests) ||
				trip.PathID != want.ID || trip.Class != a.Class {
				return nil, egress.ErrDeferred
			}
			admit := ctx
			quotaDeadline := false
			if !a.RequestUntil.IsZero() {
				if !time.Now().Before(startUntil) {
					usage.markWindowClosed()
					return nil, egress.ErrDeferred
				}
				var cancel context.CancelFunc
				admit, cancel = context.WithDeadline(ctx, startUntil)
				defer cancel()
				deadline, _ := admit.Deadline()
				quotaDeadline = deadline.Equal(startUntil)
			}
			release, err := r.rates.reserve(admit, resource, requestHost(trip))
			if err != nil {
				if quotaDeadline && ctx.Err() == nil && (admit.Err() != nil || errors.Is(err, errLocalAdmissionDeadline)) {
					usage.markWindowClosed()
					return nil, egress.ErrDeferred
				}
				return nil, err
			}
			if admit.Err() != nil || !r.ready() || !usage.countIfAvailable(a.Requests) {
				release(collectors.Usage{})
				if quotaDeadline && ctx.Err() == nil && admit.Err() != nil {
					usage.markWindowClosed()
				}
				return nil, egress.ErrDeferred
			}
			return func(used collectors.Usage) {
				release(used)
				usage.complete(a.Policy, used)
				if used.Outcome == "transport" && used.FailureStage != "" {
					r.log.Warn("upstream transport failed", "work_id", a.Work.ID, "kind", a.Work.Kind,
						"egress_group", a.Group, "stage", used.FailureStage, "latency_ms", used.Latency.Milliseconds())
				}
			}, nil
		},
	}
	if ctx.Err() != nil || !r.ready() {
		return usage.submission(a, collectors.Result{}), ctx.Err() == nil
	}
	result, err := r.execute(ctx, req, options)
	if err != nil {
		result = collectors.Result{State: "failed", Code: "collector_invalid_result", EgressRegion: sample[p].Region}
	}
	result = closeGrantResult(a.ValidUntil, req, result)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		usage.markExecutionDeadline(&result)
	}
	submitted := usage.submission(a, result)
	// A grant can end before the Work lease. Send the real observations
	// produced before that request cutoff; the Center still fences the write.
	validCompletion := ctx.Err() == nil || (errors.Is(ctx.Err(), context.DeadlineExceeded) && result.State != "")
	return submitted, validCompletion
}

func closeGrantResult(cutoff time.Time, request collectors.Request, result collectors.Result) collectors.Result {
	if !slices.ContainsFunc(result.Sections, func(section collectors.Section) bool { return !section.ObservedAt.Before(cutoff) }) {
		return result
	}

	// Keep evidence collected inside the grant even when a later section
	// missed its deadline. The receiving Center validates the same fields.
	result.Sections = slices.DeleteFunc(slices.Clone(result.Sections), func(section collectors.Section) bool {
		return !section.ObservedAt.Before(cutoff)
	})
	if kept, err := collectors.Normalize(request, result); err == nil {
		return kept
	}
	result.State, result.Code = "partial", "request_window_closed"
	if kept, err := collectors.Normalize(request, result); err == nil {
		return kept
	}
	return collectors.Result{State: "failed", Code: "request_window_closed", EgressRegion: result.EgressRegion}
}

func (r *runtime) submit(ctx context.Context, a protocol.Assignment, submission protocol.Submission) {
	body, err := json.Marshal(protocol.ResultsRequest{Version: protocol.Version, BootID: r.boot, Results: []protocol.Submission{submission}})
	if err != nil || len(body) > protocol.MaxResultBody {
		r.log.Warn("worker result exceeded submission bounds", "work_id", a.Work.ID)
		return
	}
	deadline := minTime(a.Work.LeaseUntil.Add(centerRequestTimeout), time.Now().Add(30*time.Second))
	submitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for attempt := range 6 {
		var ack protocol.ResultsResponse
		status, err := r.api.send(submitCtx, protocol.ResultsPath, body, &ack)
		if err == nil && ack.Version == protocol.Version && len(ack.Receipts) == 1 && ack.Receipts[0].WorkID == a.Work.ID {
			switch ack.Receipts[0].Status {
			case "accepted", "conflict":
				return
			case "invalid":
				r.log.Warn("Center rejected worker result", "work_id", a.Work.ID, "kind", a.Work.Kind, "result_state", submission.Result.State, "reason", submission.Result.Code)
				return
			}
		}
		if status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusTooManyRequests {
			return
		}
		if !sleepContext(submitCtx, (200*time.Millisecond)<<attempt) {
			break
		}
	}
	if ctx.Err() == nil {
		r.log.Warn("worker result receipt unconfirmed", "work_id", a.Work.ID)
	}
}
