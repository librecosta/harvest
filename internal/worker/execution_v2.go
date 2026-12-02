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
	mu       sync.Mutex
	requests int
	cooldown time.Duration
	latency  time.Duration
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
	return true
}

func (u *usageTotals) complete(policy protocol.Policy, usage collectors.Usage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.latency += usage.Latency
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
		Result: result, Requests: u.requests, RetryAfterSeconds: retry, LatencyMillis: latency, Deferred: deferred}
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
	// Send the actual local path's diagnostic metadata and canonical region to the transport.
	a.Network.Paths = []egress.Advertisement{sample[p]}
	options := collectors.NetworkOptions{
		Plan: a.Network, RequestTimeout: time.Duration(a.Policy.TimeoutSeconds) * time.Second, CatalogKey: r.cfg.SteamCatalogKey,
		Admit: func(ctx context.Context, trip collectors.RoundTrip) (func(collectors.Usage), error) {
			if ctx.Err() != nil || !r.ready() || !usage.available(a.Requests) ||
				trip.PathID != want.ID || trip.Class != a.Class {
				return nil, egress.ErrDeferred
			}
			release, err := r.rates.reserve(ctx, resource, requestHost(trip))
			if err != nil {
				return nil, err
			}
			if ctx.Err() != nil || !r.ready() || !usage.countIfAvailable(a.Requests) {
				release(collectors.Usage{})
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
	var result collectors.Result
	for attempt := 0; attempt < a.Policy.MaxAttempts; attempt++ {
		if ctx.Err() != nil || !r.ready() {
			break
		}
		var err error
		result, err = r.execute(ctx, req, options)
		if err != nil {
			result = collectors.Result{State: "failed", Code: "collector_invalid_result", EgressRegion: sample[p].Region}
			break
		}
		if result.State != "failed" || !retryableResult(result.Code) || collectors.MaxRequests(req) != 1 ||
			!usage.available(a.Requests) || attempt+1 >= a.Policy.MaxAttempts {
			break
		}
		if !sleepContext(ctx, time.Duration(a.Policy.RetrySeconds)*time.Second) {
			break
		}
	}
	result = closeGrantResult(a.ValidUntil, req.Kind, result)
	submitted := usage.submission(a, result)
	// A grant can end before the Work lease. Send the real observations
	// produced before that request cutoff; the Center still fences the write.
	validCompletion := ctx.Err() == nil || (errors.Is(ctx.Err(), context.DeadlineExceeded) && result.State != "")
	return submitted, validCompletion
}

func closeGrantResult(cutoff time.Time, kind string, result collectors.Result) collectors.Result {
	if !slices.ContainsFunc(result.Sections, func(section collectors.Section) bool { return !section.ObservedAt.Before(cutoff) }) {
		return result
	}

	// A provider can produce cancellation diagnostics after its grant expires.
	// Settle the real requests without accepting late provider evidence.
	if result.State == "failed" && kind != "web.assets" {
		result.Sections = nil
		return result
	}
	return collectors.Result{State: "failed", Code: "request_window_closed", EgressRegion: result.EgressRegion}
}

func retryableResult(code string) bool {
	switch code {
	case "transport_error", "timeout", "upstream_unavailable", "proxy_unavailable", "resolver_unavailable":
		return true
	default:
		return false
	}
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
