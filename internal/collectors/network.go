package collectors

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/provider"
)

// RoundTrip identifies one outbound connection's admission scope.
type RoundTrip struct {
	Class  string
	PathID string
	Method string
	Target string
}

type Usage struct {
	Outcome      string
	FailureStage string
	RetryAfter   time.Duration
	Latency      time.Duration
	Bytes        int64
}

type NetworkOptions struct {
	Plan           egress.Plan
	RequestTimeout time.Duration
	CatalogKey     string

	// Admit is called immediately before each outgoing request. Returning
	// egress.ErrDeferred leaves the request unsent. A successful admission
	// must return a completion callback (which may be a no-op).
	Admit func(context.Context, RoundTrip) (func(Usage), error)
}

type failedClient struct{ err error }

func (c failedClient) Do(*http.Request) (*http.Response, error) { return nil, c.err }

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
		(task.Scope.EgressRegion != "" && !strings.EqualFold(task.Scope.EgressRegion, options.Plan.Paths[0].Region)) ||
		(op.Network.SteamCatalog && options.CatalogKey == "") {
		return Result{}, ErrRequest
	}
	task.Scope.EgressRegion = options.Plan.Paths[0].Region
	if task.Scope.EgressRegion == "" || !task.Scope.Valid() {
		return Result{}, ErrRequest
	}
	result, err := e.collect(ctx, req.Kind, op, task, options, req.AssetPage)
	result.EgressRegion = task.Scope.EgressRegion
	return result, err
}

func (e *Executor) collect(ctx context.Context, kind string, op operation, task provider.Task, options NetworkOptions, assetPage jsontext.Value) (Result, error) {
	var robots jsontext.Value
	if op.Network.Robots {
		robotsOp := operations["web.robots"]
		robotsTask := task
		robotsTask.Offer, robotsTask.Params = robotsOp.Offer, jsontext.Value("{}")
		res, err := e.execute(ctx, robotsOp, robotsTask, options, nil)
		if err != nil {
			return Result{}, err
		}
		if res.State != "succeeded" {
			client := failedClient{egress.ErrRobotsUnknown}
			code := "robots_unavailable"
			switch res.Code {
			case "network_quota_deferred", "network_budget_exhausted":
				code = res.Code
				client.err = egress.ErrDeferred
			case "upstream_throttled", "upstream_auth":
				code = res.Code
			}
			if kind == "web.assets" {
				return unavailableAssets(code), nil
			}
			return collect(ctx, op, task, client)
		}
		robots = res.Sections[0].Data
	}
	if kind == "web.assets" {
		return runAssets(task, assetPage, func(op operation, task provider.Task) (Result, error) {
			return e.execute(ctx, op, task, options, robots)
		})
	}
	return e.execute(ctx, op, task, options, robots)
}

func (e *Executor) execute(ctx context.Context, op operation, task provider.Task, options NetworkOptions, robots jsontext.Value) (Result, error) {
	target := egress.WebDestination{Origin: task.ExternalKey, Path: task.WebPath, SteamCatalogKey: options.CatalogKey}
	if op.Network.Steam {
		target.SteamURI = provider.SteamRequestURI(op.Capability.Capability, task.ExternalKey, task.Params)
	}
	gate := &localGate{
		executor: e, options: options, source: op.Network, class: Class(op.Capability.Capability),
		target: task.ExternalKey, robots: robots, calls: make(map[uuid.UUID]localCall),
		redirects: make(map[uuid.UUID]string),
	}
	source := *op.Network
	source.ContextTimeout = true
	session := e.pool.Session(ctx, options.Plan, source, task.Namespace, task.Offer.Capability, gate, target)
	defer session.Close()
	return collect(ctx, op, task, session.Client())
}

type localCall struct {
	complete func(Usage)
	start    time.Time
}

// localGate adapts the transport's request-local hooks to in-process worker
// admission. It owns only the bounded state of a single collection operation.
type localGate struct {
	executor  *Executor
	options   NetworkOptions
	source    *egress.Source
	class     string
	target    string
	robots    jsontext.Value
	mu        sync.Mutex
	count     int32
	calls     map[uuid.UUID]localCall
	redirects map[uuid.UUID]string
}

func (g *localGate) Acquire(ctx context.Context, intent egress.Intent) (egress.Grant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return egress.Grant{}, err
	}
	if g.count >= g.source.MaxRequests {
		return egress.Grant{}, egress.ErrBudget
	}
	if intent.Previous != (uuid.UUID{}) && g.redirects[intent.Previous] != egress.RedirectDigest(intent.Destination+intent.RequestURI) {
		return egress.Grant{}, egress.ErrPolicy
	}
	if g.source.Robots {
		allowed, err := provider.AllowsRobots(g.robots, intent.RequestURI)
		if err != nil {
			return egress.Grant{}, egress.ErrRobotsUnknown
		}
		if !allowed {
			return egress.Grant{}, egress.ErrRobotsBlocked
		}
	}
	var endpoint string
	if intent.RDAPStage != 0 {
		var err error
		endpoint, err = g.rdapEndpoint(intent.RDAPStage)
		if err != nil {
			return egress.Grant{}, err
		}
	}
	if !slices.ContainsFunc(g.options.Plan.Paths, func(path egress.Advertisement) bool { return path.ID == intent.PathID }) {
		return egress.Grant{}, egress.ErrPolicy
	}
	complete, err := g.options.Admit(ctx, RoundTrip{g.class, intent.PathID, intent.Method, g.target})
	if err != nil {
		return egress.Grant{}, err
	}
	if complete == nil {
		return egress.Grant{}, egress.ErrPolicy
	}
	id := uuid.NewV7()
	g.count++
	delete(g.redirects, intent.Previous)
	g.calls[id] = localCall{complete, time.Now()}
	return egress.Grant{ID: id, LocalTimeout: g.options.RequestTimeout, Endpoint: endpoint}, nil
}

func (g *localGate) rdapEndpoint(stage int16) (string, error) {
	e := g.executor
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
		if endpoint := e.bootstrap.Endpoint(g.target); endpoint != "" {
			return endpoint, nil
		}
		return "", egress.ErrRegistryMissing
	default:
		return "", egress.ErrPolicy
	}
	return "", nil
}

func (g *localGate) Finish(_ context.Context, id uuid.UUID, usage egress.Usage) {
	g.mu.Lock()
	c, ok := g.calls[id]
	if ok {
		delete(g.calls, id)
		if usage.RedirectDigest != "" {
			g.redirects[id] = usage.RedirectDigest
		}
	}
	g.mu.Unlock()
	if !ok {
		return
	}
	if len(usage.Bootstrap) != 0 {
		if bootstrap, err := egress.ParseBootstrap(usage.Bootstrap); err == nil {
			e := g.executor
			e.mu.Lock()
			e.bootstrap, e.expires = bootstrap, time.Now().Add(24*time.Hour)
			e.mu.Unlock()
		}
	}
	c.complete(Usage{Outcome: usage.Outcome, FailureStage: usage.FailureStage, RetryAfter: usage.RetryAfter,
		Latency: time.Since(c.start), Bytes: usage.Bytes})
}
