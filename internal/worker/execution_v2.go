package worker

import (
	"context"
	json "encoding/json/v2"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/protocol"
	"github.com/librecosta/harvest/internal/provider"
)

type usageTotals struct {
	mu           sync.Mutex
	requests     int
	retryAfter   time.Duration
	halted       bool
	latency      time.Duration
	failureStage string
	httpStatus   int
	started      time.Time
	finished     time.Time
	windowClosed bool
}

func (u *usageTotals) available(limit int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.requests < limit && !u.halted
}

func (u *usageTotals) countIfAvailable(limit int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.requests >= limit || u.halted {
		return false
	}
	u.requests++
	if u.started.IsZero() {
		u.started = time.Now().UTC()
	}
	return true
}

func (u *usageTotals) complete(class string, policy protocol.Policy, usage provider.Usage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.latency += usage.Latency
	u.httpStatus = usage.HTTPStatus
	u.finished = time.Now().UTC()
	if usage.FailureStage != "" {
		u.failureStage = usage.FailureStage
	}
	cooldown := sharedCooldown(class, policy, usage)
	if usage.Outcome == "throttled" {
		u.halted = true
		u.retryAfter = max(u.retryAfter, usage.RetryAfter)
	}
	u.halted = u.halted || cooldown > 0
	u.retryAfter = max(u.retryAfter, cooldown)
}

func (u *usageTotals) submission(a protocol.Assignment, result provider.Result) protocol.Submission {
	u.mu.Lock()
	defer u.mu.Unlock()
	retry := int(u.retryAfter / time.Second)
	if u.retryAfter%time.Second != 0 {
		retry++
	}
	retry = min(retry, math.MaxInt32)
	var latency int64
	var httpStatus int
	if a.Work.Kind == "steam.players" && u.requests == 1 && u.httpStatus >= 100 && u.httpStatus <= 599 {
		httpStatus = u.httpStatus
	}
	deferred := u.requests == 0 && !protocol.TerminalWithoutRequest(a.Class, result)
	if u.requests > 0 {
		latency = min((u.latency / time.Duration(u.requests)).Milliseconds(), int64(a.Policy.TimeoutSeconds)*1000)
	} else if deferred {
		result = provider.Result{}
	}
	return protocol.Submission{Lease: a.Work.LeaseToken, AllowanceID: a.AllowanceID,
		Result: result, Requests: u.requests, RetryAfterSeconds: retry, LatencyMillis: latency, FailureStage: u.failureStage, Deferred: deferred,
		HTTPStatus: httpStatus, RequestStarted: u.started, RequestFinished: u.finished, RequestWindowClosed: u.windowClosed}
}

func (u *usageTotals) markWindowClosed() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.windowClosed = true
}

func (u *usageTotals) markExecutionDeadline(result *provider.Result) {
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

func (r *runtime) collect(ctx context.Context, req provider.Request, a protocol.Assignment) (protocol.Submission, bool) {
	want := a.Network.Paths[0]
	sample := r.pool.Advertise(int32(r.cfg.Concurrency))
	p := slices.IndexFunc(sample, func(path egress.Advertisement) bool {
		return want.ID == path.ID && want.Profile == path.Profile && want.Mode == path.Mode && want.Kind == path.Kind &&
			strings.EqualFold(want.Region, path.Region) && (path.State == "healthy" || path.State == "degraded")
	})
	usage := &usageTotals{}
	if p < 0 || !r.ready() {
		return usage.submission(a, provider.Result{}), ctx.Err() == nil
	}
	resource := rateKey{a.Group, a.Class}
	startUntil := a.RequestUntil.Add(-authorizationMargin)
	// Send the actual local path's diagnostic metadata and canonical region to the transport.
	a.Network.Paths = []egress.Advertisement{sample[p]}
	options := provider.NetworkOptions{
		Plan: a.Network, RequestTimeout: time.Duration(a.Policy.TimeoutSeconds) * time.Second,
		Admit: func(ctx context.Context, trip provider.RoundTrip) (func(provider.Usage), error) {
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
				release(provider.Usage{})
				if quotaDeadline && ctx.Err() == nil && admit.Err() != nil {
					usage.markWindowClosed()
				}
				return nil, egress.ErrDeferred
			}
			return func(used provider.Usage) {
				release(used)
				usage.complete(a.Class, a.Policy, used)
				if used.Outcome == "transport" && used.FailureStage != "" {
					r.log.Warn("upstream transport failed", "work_id", a.Work.ID, "kind", a.Work.Kind,
						"egress_group", a.Group, "stage", used.FailureStage, "latency_ms", used.Latency.Milliseconds())
				}
			}, nil
		},
	}
	if ctx.Err() != nil || !r.ready() {
		return usage.submission(a, provider.Result{}), ctx.Err() == nil
	}
	result, err := r.execute(ctx, req, options)
	if err != nil {
		result = provider.Result{State: "failed", Code: "collector_invalid_result", EgressRegion: sample[p].Region}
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

func closeGrantResult(cutoff time.Time, request provider.Request, result provider.Result) provider.Result {
	if !slices.ContainsFunc(result.Sections, func(section provider.Section) bool { return !section.ObservedAt.Before(cutoff) }) {
		return result
	}

	// Keep evidence collected inside the grant even when a later section
	// missed its deadline. The receiving Center validates the same fields.
	result.Sections = slices.DeleteFunc(slices.Clone(result.Sections), func(section provider.Section) bool {
		return !section.ObservedAt.Before(cutoff)
	})
	if kept, err := provider.Normalize(request, result); err == nil {
		return kept
	}
	result.State, result.Code = "partial", "request_window_closed"
	if kept, err := provider.Normalize(request, result); err == nil {
		return kept
	}
	return provider.Result{State: "failed", Code: "request_window_closed", EgressRegion: result.EgressRegion}
}

func (r *runtime) submit(ctx context.Context, a protocol.Assignment, submission protocol.Submission) {
	deadline := minTime(a.Work.LeaseUntil.Add(centerRequestTimeout), time.Now().Add(30*time.Second))
	submitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	log := r.log.With("operation", "worker_result", "kind", a.Work.Kind, "work_id", a.Work.ID, "grant_id", a.AllowanceID)
	code := r.deliverResult(submitCtx, log, submission)
	if code == "" || submission.Requests == 0 || submission.Deferred {
		return
	}
	// Report the failed attempt through the same lease, grant and usage accounting.
	// Never replace the result again if the failure report itself is rejected.
	submission.Result = provider.Result{State: "failed", Code: code, EgressRegion: submission.Result.EgressRegion}
	r.deliverResult(submitCtx, log.With("failure_report", true), submission)
}

// Only a definitive rejection before any ambiguous delivery allows a different payload.
func (r *runtime) deliverResult(ctx context.Context, log *slog.Logger, submission protocol.Submission) string {
	body, err := json.Marshal(protocol.ResultsRequest{Version: protocol.Version, BootID: r.boot, Results: []protocol.Submission{submission}})
	log = log.With("body_bytes", len(body))
	if err != nil {
		log.Warn("worker result not sent", "http_status", 0, "failure", "encoding")
		return "collector_invalid_result"
	}
	if len(body) > protocol.MaxResultBody {
		log.Warn("worker result not sent", "http_status", 0, "failure", "body_too_large")
		return "result_too_large"
	}
	const attempts = 6
	for attempt := range attempts {
		var ack protocol.ResultsResponse
		status, err := r.api.send(ctx, protocol.ResultsPath, body, &ack)
		if err == nil && ack.Version == protocol.Version && len(ack.Receipts) == 1 && ack.Receipts[0].WorkID == submission.Lease.ID {
			switch ack.Receipts[0].Status {
			case "accepted":
				return ""
			case "conflict":
				log.Warn("worker result fenced", "http_status", status, "failure", "lease_conflict")
				return ""
			case "invalid":
				log.Warn("Center rejected worker result", "http_status", status, "failure", "invalid_result")
				if attempt == 0 {
					return "result_rejected"
				}
				return ""
			}
		}
		if status >= http.StatusBadRequest && status < http.StatusInternalServerError && status != http.StatusTooManyRequests {
			log.Warn("worker result rejected", "http_status", status, "failure", "http_rejected")
			if attempt == 0 {
				switch status {
				case http.StatusRequestEntityTooLarge:
					return "result_too_large"
				case http.StatusBadRequest, http.StatusUnprocessableEntity:
					return "result_rejected"
				}
			}
			return ""
		}
		// The Center may already have committed. Retry only these exact bytes.
		if attempt == 0 {
			failure := "http_error"
			switch status {
			case 0:
				failure = "transport"
			case http.StatusOK:
				failure = "invalid_receipt"
			case http.StatusTooManyRequests:
				failure = "rate_limited"
			}
			log.Warn("worker result receipt unconfirmed", "http_status", status, "failure", failure)
		}
		if attempt+1 == attempts || !sleepContext(ctx, (200*time.Millisecond)<<attempt) {
			log.Warn("worker result delivery stopped", "http_status", status, "failure", "unconfirmed", "attempts", attempt+1)
			break
		}
	}
	return ""
}
