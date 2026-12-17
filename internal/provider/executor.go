package provider

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/librecosta/harvest/internal/egress"
)

// RoundTrip identifies one outbound connection's admission scope.
type RoundTrip struct {
	Class  string
	PathID string
	Method string
	Target string
}

type Usage struct {
	HTTPStatus   int
	Outcome      string
	FailureStage string
	RetryAfter   time.Duration
	Latency      time.Duration
	Bytes        int64
}

type NetworkOptions struct {
	Plan           egress.Plan
	RequestTimeout time.Duration

	// Admit is called immediately before each outgoing request. Returning
	// egress.ErrDeferred leaves the request unsent. A successful admission
	// must return a completion callback (which may be a no-op).
	Admit func(context.Context, RoundTrip) (func(Usage), error)
}

// Executor binds compiled collection operations to the worker's network pool.
// RDAP caches only the parsed public IANA registry map, never response bodies.
type Executor struct {
	pool      *egress.Pool
	mu        sync.Mutex
	bootstrap egress.Bootstrap
	expires   time.Time
}

func NewExecutor(pool *egress.Pool) *Executor {
	return &Executor{pool: pool}
}

func (e *Executor) Collect(ctx context.Context, req Request, options NetworkOptions) (Result, error) {
	op, task, err := prepare(req)
	if err != nil {
		return Result{}, err
	}
	if e.pool == nil || options.Admit == nil || options.RequestTimeout < time.Millisecond ||
		options.RequestTimeout > time.Hour || len(options.Plan.Paths) != 1 ||
		(task.Scope.EgressRegion != "" && !strings.EqualFold(task.Scope.EgressRegion, options.Plan.Paths[0].Region)) {
		return Result{}, ErrRequest
	}
	task.Scope.EgressRegion = options.Plan.Paths[0].Region
	if task.Scope.EgressRegion == "" || !task.Scope.Valid() {
		return Result{}, ErrRequest
	}
	result, err := e.execute(ctx, op, task, options)
	result.EgressRegion = task.Scope.EgressRegion
	return result, err
}

func (e *Executor) execute(ctx context.Context, op Operation, task SourceRequest, options NetworkOptions) (Result, error) {
	target := egress.WebDestination{Origin: task.ExternalKey}
	if op.Network.Steam {
		target.SteamURI = SteamRequestURI(op.Kind, task.ExternalKey, task.Params)
		if op.Kind == SteamEvents {
			p, _ := Object[steamEventsParams](task.Params)
			target.SteamSupplementURI = p.newsURI(task.ExternalKey)
		}
	}
	admit := func(ctx context.Context, req egress.Request) (egress.Admission, error) {
		var endpoint string
		if req.RDAPStage != 0 {
			var err error
			endpoint, err = e.rdapEndpoint(task.ExternalKey, req.RDAPStage)
			if err != nil {
				return egress.Admission{}, err
			}
		}
		complete, err := options.Admit(ctx, RoundTrip{op.Class, req.PathID, req.Method, task.ExternalKey})
		if err != nil {
			return egress.Admission{}, err
		}
		start := time.Now()
		return egress.Admission{Endpoint: endpoint, Complete: func(usage egress.Usage) {
			if len(usage.Bootstrap) != 0 {
				if bootstrap, err := egress.ParseBootstrap(usage.Bootstrap); err == nil {
					e.mu.Lock()
					e.bootstrap, e.expires = bootstrap, time.Now().Add(24*time.Hour)
					e.mu.Unlock()
				}
			}
			complete(Usage{HTTPStatus: usage.HTTPStatus, Outcome: usage.Outcome, FailureStage: usage.FailureStage, RetryAfter: usage.RetryAfter, Latency: time.Since(start), Bytes: usage.Bytes})
		}}, nil
	}
	session := e.pool.Session(ctx, options.Plan, *op.Network, op.Kind, options.RequestTimeout, admit, target)
	defer session.Close()
	return op.Execute(ctx, task, session.Client()), nil
}

func (e *Executor) rdapEndpoint(target string, stage int16) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	current := time.Now().Before(e.expires)
	switch stage {
	case egress.RDAPBootstrap:
		if current {
			return "", egress.ErrBootstrapReady
		}
	case egress.RDAPLookup:
		if !current {
			return "", egress.ErrBootstrapRequired
		}
		if endpoint := e.bootstrap.Endpoint(target); endpoint != "" {
			return endpoint, nil
		}
		return "", egress.ErrRegistryMissing
	default:
		return "", egress.ErrPolicy
	}
	return "", nil
}
