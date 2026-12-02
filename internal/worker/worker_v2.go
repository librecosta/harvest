// Package worker runs the Harvest V2 acquisition worker.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/protocol"
)

const (
	authorizationMargin = 100 * time.Millisecond
	heartbeatInterval   = 2 * time.Second
	claimInterval       = 500 * time.Millisecond
)

type executeCollection func(context.Context, collectors.Request, collectors.NetworkOptions) (collectors.Result, error)

type activeWork struct {
	assignment protocol.Assignment
	cancel     context.CancelFunc
}

type runtime struct {
	cfg     config.V2Worker
	log     *slog.Logger
	boot    uuid.UUID
	api     *workerClient
	pool    *egress.Pool
	execute executeCollection
	rates   *localRates

	mu              sync.Mutex
	authorizedUntil time.Time
	authTimer       *time.Timer
	active          map[uuid.UUID]*activeWork
	workers         sync.WaitGroup
}

func Run(ctx context.Context, cfg config.V2Worker, logger *slog.Logger) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if logger == nil {
		logger = slog.Default()
	}
	pool := egress.NewPool(cfg.Egress)
	defer pool.Close()
	r := newRuntime(cfg, logger, pool, collectors.NewExecutor(pool).Collect)
	defer r.api.http.CloseIdleConnections()
	if err := r.rates.loadStore(cfg.StateFile, cfg.Name); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.HTTP.Listen)
	if err != nil {
		return errors.New("worker health listener failed")
	}
	return r.run(ctx, listener)
}

func newRuntime(cfg config.V2Worker, logger *slog.Logger, pool *egress.Pool, execute executeCollection) *runtime {
	return &runtime{cfg: cfg, log: logger, boot: uuid.NewV7(), api: newWorkerClient(cfg.Center),
		pool: pool, execute: execute, rates: newLocalRates(), active: make(map[uuid.UUID]*activeWork)}
}

func (r *runtime) run(parent context.Context, listener net.Listener) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var loops sync.WaitGroup
	stop := make(chan error, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		status := http.StatusServiceUnavailable
		if ctx.Err() == nil && r.ready() {
			status = http.StatusOK
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
	})
	health := &http.Server{Handler: mux, ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second}
	loops.Go(func() {
		if err := health.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			stop <- errors.New("worker health listener stopped")
		}
	})
	loops.Go(func() {
		if err := r.heartbeats(ctx); err != nil {
			stop <- err
		}
	})
	loops.Go(func() { r.claims(ctx) })
	loops.Go(func() {
		for ctx.Err() == nil {
			r.pool.Probe(ctx)
			if !sleepContext(ctx, 5*time.Second) {
				return
			}
		}
	})
	var err error
	select {
	case <-ctx.Done():
	case err = <-stop:
	}
	cancel()
	r.revoke()
	_ = health.Close()
	loops.Wait()
	r.workers.Wait()
	return err
}

func (r *runtime) ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.authorizedUntil) && r.rates.healthy()
}

func (r *runtime) revoke() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revokeLocked()
}

func (r *runtime) revokeLocked() {
	if r.authTimer != nil {
		r.authTimer.Stop()
	}
	r.authorizedUntil = time.Time{}
	for _, work := range r.active {
		work.cancel()
	}
}

func (r *runtime) heartbeats(ctx context.Context) error {
	for ctx.Err() == nil {
		r.mu.Lock()
		reported := make(map[collection.LeaseToken]*activeWork, len(r.active))
		leases := make([]collection.LeaseToken, 0, len(r.active))
		for _, active := range r.active {
			token := active.assignment.Work.LeaseToken
			reported[token] = active
			leases = append(leases, token)
		}
		r.mu.Unlock()
		var heartbeat protocol.HeartbeatResponse
		status, err := r.api.request(ctx, protocol.HeartbeatPath, protocol.HeartbeatRequest{
			Version: protocol.Version, BootID: r.boot, Paths: r.pool.Advertise(int32(r.cfg.Concurrency)),
			Leases: leases, Catalog: r.cfg.SteamCatalogKey != "",
		}, &heartbeat)
		if err == nil {
			if heartbeat.Version != protocol.Version {
				return errors.New("worker and Center protocol versions differ")
			}
			r.acceptHeartbeat(heartbeat, reported)
		} else if status == http.StatusUnauthorized {
			return errors.New("Center rejected worker authentication")
		} else if status == http.StatusConflict || status == http.StatusForbidden {
			r.revoke()
		}
		if !sleepContext(ctx, heartbeatInterval) {
			break
		}
	}
	return nil
}

func (r *runtime) acceptHeartbeat(heartbeat protocol.HeartbeatResponse, reported map[collection.LeaseToken]*activeWork) {
	r.mu.Lock()
	defer r.mu.Unlock()
	deadline := heartbeat.AuthorizedUntil.Add(-authorizationMargin)
	now := time.Now()
	if !now.Before(deadline) || deadline.After(now.Add(5*time.Minute)) {
		r.revokeLocked()
		return
	}
	if r.authTimer != nil {
		r.authTimer.Stop()
	}
	first := r.authorizedUntil.IsZero()
	if first && !r.rates.refreshStore() {
		r.revokeLocked()
		return
	}
	r.authorizedUntil = deadline
	r.authTimer = time.AfterFunc(time.Until(deadline), func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.authorizedUntil.Equal(deadline) {
			r.revokeLocked()
		}
	})
	for token, active := range reported {
		if r.active[token.ID] == active && !slices.Contains(heartbeat.Leases, token) {
			active.cancel()
		}
	}
	if first {
		r.log.Info("worker authorized", "worker_name", r.cfg.Name)
	}
}

func (r *runtime) claims(ctx context.Context) {
	for ctx.Err() == nil {
		delay := claimInterval
		r.mu.Lock()
		slots := min(r.cfg.Concurrency-len(r.active), protocol.MaxSlots)
		authorized := time.Now().Before(r.authorizedUntil)
		r.mu.Unlock()
		if authorized && slots > 0 && r.rates.healthy() {
			var claim protocol.ClaimResponse
			status, err := r.api.request(ctx, protocol.ClaimPath, protocol.ClaimRequest{
				Version: protocol.Version, BootID: r.boot, Slots: slots, Catalog: r.cfg.SteamCatalogKey != "",
			}, &claim)
			switch {
			case status == http.StatusConflict || status == http.StatusUnauthorized || status == http.StatusForbidden:
				r.revoke()
			case err == nil && claim.Version == protocol.Version && len(claim.Work) <= slots:
				for _, assignment := range claim.Work {
					r.startWork(ctx, assignment)
				}
				if claim.RetryAfterMillis > 0 {
					delay = max(delay, time.Duration(min(5000, claim.RetryAfterMillis))*time.Millisecond)
				}
			}
		}
		if !sleepContext(ctx, delay) {
			return
		}
	}
}

func (r *runtime) startWork(ctx context.Context, a protocol.Assignment) {
	w := a.Work
	req := collectors.Request{Provider: w.Provider, Kind: w.Kind, Key: w.CanonicalSourceKey, Scope: collectors.Scope(w.Scope), Params: w.Params, AssetPage: w.AssetPage}
	now := time.Now()
	deadline := assignmentDeadline(now, a)
	if !validAssignment(a, req) || !now.Before(deadline) || !a.ValidFrom.Before(deadline) || req.Kind == "steam.catalog" && r.cfg.SteamCatalogKey == "" {
		return
	}
	r.mu.Lock()
	if !time.Now().Before(r.authorizedUntil) || len(r.active) >= r.cfg.Concurrency || r.active[w.ID] != nil {
		r.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	active := &activeWork{assignment: a, cancel: cancel}
	r.active[w.ID] = active
	r.rates.setup(rateKey{a.Group, a.Class}, a.Policy)
	r.mu.Unlock()
	r.workers.Go(func() {
		defer func() {
			cancel()
			r.mu.Lock()
			delete(r.active, w.ID)
			r.mu.Unlock()
		}()
		if delay := time.Until(a.ValidFrom); delay > 0 && !sleepContext(runCtx, delay) {
			return
		}
		result, ok := r.collect(runCtx, req, a)
		if ok && ctx.Err() == nil {
			r.submit(ctx, a, result)
		}
	})
}

func assignmentDeadline(received time.Time, a protocol.Assignment) time.Time {
	deadline := minTime(a.ValidUntil, minTime(a.Work.LeaseUntil, a.Work.WindowEnd))
	if !a.ValidFrom.IsZero() {
		// Bound the lease by both the center's wall clock and its original duration.
		deadline = minTime(deadline, received.Add(deadline.Sub(a.ValidFrom)))
	}
	return deadline.Add(-authorizationMargin)
}

func validAssignment(a protocol.Assignment, req collectors.Request) bool {
	w := a.Work
	if w.ID == uuid.Nil() || w.RunID == uuid.Nil() || w.LeaseID == uuid.Nil() || w.LeaseGeneration < 1 ||
		a.AllowanceID == uuid.Nil() || a.ValidUntil.After(w.LeaseUntil) || len(a.Group) == 0 || len(a.Group) > 80 ||
		!a.RequestUntil.IsZero() && (a.RequestUntil.After(a.ValidUntil) || !a.RequestUntil.After(a.ValidFrom)) ||
		a.Class == "" || a.Class != collectors.Class(req.Kind) || collectors.MaxRequests(req) == 0 ||
		a.Requests <= 0 || a.Requests > 128 || a.Requests > a.Policy.Requests || !validPolicy(a.Policy) || len(a.Network.Paths) != 1 {
		return false
	}
	path := a.Network.Paths[0]
	return path.Profile == a.Network.Profile && path.Mode == a.Network.Mode &&
		(path.Region != "" && (w.Scope.EgressRegion == "" || strings.EqualFold(path.Region, w.Scope.EgressRegion)))
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
