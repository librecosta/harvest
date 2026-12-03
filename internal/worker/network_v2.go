package worker

import (
	"context"
	"errors"
	"math"
	"net/url"
	"sync"
	"time"

	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/protocol"
	"github.com/librecosta/harvest/internal/provider"
)

var errLocalAdmissionDeadline = errors.Join(egress.ErrDeferred, context.DeadlineExceeded)

type rateKey struct{ group, class string }

type groupRate struct {
	policy   protocol.Policy
	tick     time.Time
	tokens   float64
	inFlight int
	cooldown time.Time
}

// localRates applies a token bucket to each physical egress group and request
// class. Center grants remain the separate upper bound per Work. Cold buckets
// start empty so a worker restart cannot grant itself a new burst.
type localRates struct {
	mu      sync.Mutex
	groups  map[rateKey]*groupRate
	hosts   map[string]struct{}
	changed chan struct{}
	store   *cooldownStore
	failed  bool
}

func newLocalRates() *localRates {
	return &localRates{groups: make(map[rateKey]*groupRate), hosts: make(map[string]struct{}), changed: make(chan struct{})}
}

func (l *localRates) setup(key rateKey, policy protocol.Policy) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	g := l.groups[key]
	if g == nil {
		g = &groupRate{tick: now}
		l.groups[key] = g
	} else if g.policy.WindowSeconds != 0 {
		g.refill(now)
		g.tokens = min(g.tokens, float64(policy.Burst))
	} else if now.After(g.tick) {
		g.tick = now
	}
	g.policy = policy
	l.notify()
}

func (l *localRates) healthy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.failed
}

func (g *groupRate) refill(now time.Time) {
	if now.After(g.tick) {
		g.tokens = min(float64(g.policy.Burst), g.tokens+now.Sub(g.tick).Seconds()*g.rate())
		g.tick = now
	}
}

func (g *groupRate) rate() float64 {
	return float64(g.policy.Requests) / float64(g.policy.WindowSeconds)
}

func (l *localRates) reserve(ctx context.Context, key rateKey, host string) (func(provider.Usage), error) {
	for ctx.Err() == nil {
		l.mu.Lock()
		g := l.groups[key]
		now := time.Now()
		if l.failed || g == nil || key.class != provider.WebHTTP && now.Before(g.cooldown) {
			l.mu.Unlock()
			return nil, egress.ErrDeferred
		}
		g.refill(now)
		_, hostBusy := l.hosts[host]
		if g.tokens >= 1 && g.inFlight < g.policy.Concurrency && !hostBusy {
			g.tokens--
			g.inFlight++
			if host != "" {
				l.hosts[host] = struct{}{}
			}
			l.mu.Unlock()
			return func(usage provider.Usage) { l.complete(key, g, host, usage) }, nil
		}
		changed := l.changed
		delay := time.Duration(0)
		if g.tokens < 1 {
			delay = max(time.Millisecond, time.Duration(math.Ceil((1-g.tokens)/g.rate()*float64(time.Second))))
		}
		l.mu.Unlock()
		if deadline, ok := ctx.Deadline(); ok && now.Add(delay).After(deadline) {
			return nil, errLocalAdmissionDeadline
		}
		if !waitForNetwork(ctx, changed, delay) {
			return nil, egress.ErrDeferred
		}
	}
	return nil, egress.ErrDeferred
}

func waitForNetwork(ctx context.Context, changed <-chan struct{}, delay time.Duration) bool {
	if delay == 0 {
		select {
		case <-ctx.Done():
			return false
		case <-changed:
			return true
		}
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	case <-changed:
		return true
	}
}

func (l *localRates) complete(key rateKey, g *groupRate, host string, usage provider.Usage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	g.inFlight--
	delete(l.hosts, host)
	if cooldown := sharedCooldown(key.class, g.policy, usage); cooldown > 0 {
		now := time.Now()
		deadline := now.Add(cooldown)
		if deadline.After(g.cooldown) {
			g.cooldown, g.tick, g.tokens = deadline, deadline, 0
			if l.store != nil && l.store.save(key, deadline) != nil {
				l.failed = true
			}
		}
	}
	l.notify()
}

func (l *localRates) notify() {
	close(l.changed)
	l.changed = make(chan struct{})
}

func requestHost(trip provider.RoundTrip) string {
	if trip.Class != provider.WebHTTP {
		return ""
	}
	u, err := url.Parse(trip.Target)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func sharedCooldown(class string, policy protocol.Policy, usage provider.Usage) time.Duration {
	if class == provider.WebHTTP {
		return 0
	}
	if usage.Outcome != "throttled" && usage.Outcome != "denied" {
		return 0
	}
	return max(time.Duration(policy.CooldownSeconds)*time.Second, usage.RetryAfter)
}

func validPolicy(p protocol.Policy) bool {
	return p.Requests > 0 && p.Requests <= 1_000_000_000 &&
		p.WindowSeconds >= 1 && p.WindowSeconds <= 86400 &&
		p.Burst >= 1 && p.Burst <= p.Requests &&
		p.Concurrency >= 1 && p.Concurrency <= 64 &&
		p.TimeoutSeconds >= 1 && p.TimeoutSeconds <= 120 &&
		p.MaxAttempts >= 1 && p.MaxAttempts <= 5 &&
		p.RetrySeconds >= 0 && p.RetrySeconds <= 300 &&
		p.CooldownSeconds >= 0 && p.CooldownSeconds <= 86400
}
