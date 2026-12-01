package network

import (
	"context"
	json "encoding/json/v2"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/v2queries"
	"github.com/librecosta/harvest/internal/egress"
)

type OperationalStatus struct {
	CheckedAt time.Time       `json:"checked_at"`
	Nodes     []NodeStatus    `json:"nodes"`
	Policies  []PolicyStatus  `json:"policies"`
	Accounts  []AccountStatus `json:"accounts"`
}

type NodeStatus struct {
	ID          uuid.UUID `json:"id"`
	State       string    `json:"state"`
	LastCheckAt time.Time `json:"last_check_at,omitzero"`
	Capacity    int32     `json:"capacity"`
	InFlight    int64     `json:"in_flight"`
}

type PolicyStatus struct {
	EgressGroup      string    `json:"egress_group"`
	Class            string    `json:"class"`
	Booked           int64     `json:"booked"`
	Remaining        int64     `json:"remaining"`
	InFlight         int64     `json:"in_flight"`
	WindowEndsAt     time.Time `json:"window_ends_at"`
	Cooling          bool      `json:"cooling"`
	AverageLatencyMS int64     `json:"average_latency_ms"`
}

type AccountStatus struct {
	ID              string     `json:"id"`
	WindowRemaining *int64     `json:"window_remaining,omitempty"`
	DailyRemaining  *int64     `json:"daily_remaining,omitempty"`
	WindowEndsAt    *time.Time `json:"window_ends_at,omitempty"`
	DailyEndsAt     *time.Time `json:"daily_ends_at,omitempty"`
}

// Status reads measured usage and public path health without exposing a
// Worker credential or the address of a local proxy.
func (s *Service) Status(ctx context.Context) (OperationalStatus, error) {
	status := OperationalStatus{Nodes: []NodeStatus{}, Policies: []PolicyStatus{}, Accounts: []AccountStatus{}}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		status.CheckedAt = now
		status.Nodes, err = statusNodes(ctx, q, now)
		if err != nil {
			return err
		}
		accounts, err := q.ListNetworkAccounts(ctx)
		if err != nil {
			return err
		}
		accountCooling := make(map[string]bool, len(accounts))
		for _, account := range accounts {
			limits, err := accountCapacityLimit(ctx, q, account, now)
			if err != nil {
				return err
			}
			accountCooling[account.ID] = cooling(account.CooldownUntil, now)
			value := AccountStatus{ID: account.ID, WindowRemaining: limits.WindowRemaining, DailyRemaining: limits.DailyRemaining}
			if limits.WindowReset != nil {
				end := now.Add(*limits.WindowReset)
				value.WindowEndsAt = &end
			}
			if limits.DailyReset != nil {
				end := now.Add(*limits.DailyReset)
				value.DailyEndsAt = &end
			}
			status.Accounts = append(status.Accounts, value)
		}
		policies, err := q.ListNetworkPolicies(ctx)
		if err != nil {
			return err
		}
		for _, policy := range policies {
			start, end := fixedWindow(now, policy.WindowSeconds)
			usage, err := q.NetworkGroupUsage(ctx, v2queries.NetworkGroupUsageParams{EgressGroup: policy.EgressGroup,
				Class: policy.Class, AsOf: now, WindowStart: start})
			if err != nil {
				return err
			}
			latency, err := q.NetworkAverageLatency(ctx, v2queries.NetworkAverageLatencyParams{EgressGroup: policy.EgressGroup,
				Class: policy.Class, After: now.Add(-24 * time.Hour)})
			if err != nil {
				return err
			}
			isCooling := cooling(policy.CooldownUntil, now) || policy.AccountID != nil && accountCooling[*policy.AccountID]
			status.Policies = append(status.Policies, PolicyStatus{EgressGroup: policy.EgressGroup, Class: policy.Class,
				Booked: usage.Booked, Remaining: max(0, int64(policy.Requests)-usage.Booked), InFlight: usage.Active,
				WindowEndsAt: end, Cooling: isCooling, AverageLatencyMS: latency})
		}
		return nil
	})
	return status, err
}

func statusNodes(ctx context.Context, q *v2queries.Queries, now time.Time) ([]NodeStatus, error) {
	workers, err := q.ListNetworkWorkers(ctx)
	if err != nil {
		return nil, err
	}
	active := make(map[string][]egress.Advertisement, len(workers))
	for _, worker := range workers {
		if !worker.Enabled || worker.OnlineUntil == nil || !worker.OnlineUntil.After(now) {
			continue
		}
		var paths []egress.Advertisement
		if err := json.Unmarshal(worker.Advertisements, &paths); err != nil {
			return nil, err
		}
		active[worker.ID] = paths
	}
	nodes, err := q.ListNetworkNodes(ctx)
	if err != nil {
		return nil, err
	}
	live, err := q.ListLiveNetworkNodes(ctx, v2queries.ListLiveNetworkNodesParams{AsOf: now, Regions: []string{}})
	if err != nil {
		return nil, err
	}
	owned := make(map[uuid.UUID]bool, len(live))
	for _, node := range live {
		owned[node.ID] = true
	}
	result := make([]NodeStatus, 0, len(nodes))
	for _, node := range nodes {
		item := NodeStatus{ID: node.ID, State: "offline"}
		paths, online := active[node.WorkerID]
		switch {
		case !node.Enabled:
			item.State = "disabled"
		case online:
			item.State = "unadvertised"
			for _, path := range paths {
				if path.Profile != node.Profile || path.ID != node.PathID || !strings.EqualFold(path.Region, node.Region) {
					continue
				}
				item.State, item.LastCheckAt, item.Capacity = path.State, path.CheckedAt, path.Capacity
				if path.CooldownUntil.After(now) {
					item.State = "cooldown"
				} else if !owned[node.ID] && (item.State == "healthy" || item.State == "degraded") {
					item.State = "standby"
				}
				break
			}
			item.InFlight, err = q.NetworkNodeSlots(ctx, v2queries.NetworkNodeSlotsParams{NodeID: node.ID, AsOf: now})
			if err != nil {
				return nil, err
			}
		}
		result = append(result, item)
	}
	return result, nil
}
