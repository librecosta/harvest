package network

import (
	"context"
	json "encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/egress"
)

const maxNetworkRetention = 90 * 24 * time.Hour

// Prune removes a bounded batch outside both the replay and the rate-window horizon.
func (s *Service) Prune(ctx context.Context, retainFor time.Duration) (int, error) {
	if retainFor < 0 || retainFor > maxNetworkRetention {
		return 0, ErrInvalid
	}
	seconds := int32(max(retainFor, 48*time.Hour).Seconds())
	grants, err := s.q.PruneNetworkGrants(ctx, seconds)
	if err != nil {
		return 0, err
	}
	groups, err := s.q.PruneNetworkGroups(ctx)
	if err != nil {
		return int(grants), err
	}
	routes, err := s.q.PruneSourceRoutes(ctx)
	return int(grants + groups + routes), err
}

// EstimateRoutedRun uses the configured throughput of live routes over the horizon.
func (s *Service) EstimateRoutedRun(ctx context.Context, class string, groups map[string]bool, demand int64, remaining time.Duration) (CapacityEstimate, error) {
	if !validClass(class) || demand < 0 || remaining < 0 {
		return CapacityEstimate{}, ErrInvalid
	}
	input := CapacityInput{RequestClass: class, Demand: demand, Remaining: remaining, Accounts: make(map[string]CapacityLimit)}
	var hasCooldown bool
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		groupSlots, workers, err := availableGroups(ctx, q, now)
		if err != nil {
			return err
		}
		policies, err := q.ListNetworkPolicies(ctx)
		if err != nil {
			return err
		}
		rows, err := q.ListNetworkAccounts(ctx)
		if err != nil {
			return err
		}
		accounts := make(map[string]queries.HarvestV2NetworkAccount, len(rows))
		for _, row := range rows {
			accounts[row.ID] = row
		}
		candidates := make([]estimatedPath, 0, len(groupSlots))
		for _, policy := range policies {
			group := groupSlots[policy.EgressGroup]
			if policy.Class != class || !policy.Enabled || group.slots == 0 || !groups[policy.EgressGroup] {
				continue
			}
			var account queries.HarvestV2NetworkAccount
			if policy.AccountID != nil {
				account = accounts[*policy.AccountID]
			}
			budget, err := capacityBudget(ctx, q, policy, account, now)
			if err != nil {
				return err
			}
			hasCooldown = hasCooldown || budget.Cooling
			if policy.AccountID != nil && !account.Enabled {
				continue
			}
			if policy.MaxAttempts > 1 {
				// Keep ten percent of forecast requests available for retryable
				// upstream failures. Actual spending stays under the shared ledger.
				input.RetryReserve = min(demand/10, maxCapacity-demand)
			}
			millis, err := q.NetworkAverageLatency(ctx, queries.NetworkAverageLatencyParams{EgressGroup: policy.EgressGroup,
				Class: class, After: now.Add(-24 * time.Hour)})
			if err != nil {
				return err
			}
			limit := EgressCapacity{Group: policy.EgressGroup, Account: budget.AccountID, Limit: budget.Group,
				AvailableSlots: min(group.slots, int64(policy.Concurrency)), RecentLatency: time.Duration(millis) * time.Millisecond,
				FallbackLatency: time.Duration(policy.TimeoutSeconds) * time.Second}
			if budget.Account != nil {
				input.Accounts[budget.AccountID] = *budget.Account
			}
			candidates = append(candidates, estimatedPath{capacity: limit, worker: group.worker})
		}
		input.Egress = allocateWorkerSlots(candidates, workers)
		return nil
	})
	if err != nil {
		return CapacityEstimate{}, err
	}
	result, err := EstimateCapacity(input)
	if hasCooldown {
		result.LimitingFactors = append(result.LimitingFactors, "upstream_cooldown")
		slices.Sort(result.LimitingFactors)
	}
	return result, err
}

type groupAvailability struct {
	worker string
	slots  int64
}

func availableGroups(ctx context.Context, q *queries.Queries, now time.Time) (map[string]groupAvailability, map[string]int64, error) {
	nodes, err := q.ListLiveNetworkNodes(ctx, now)
	if err != nil {
		return nil, nil, err
	}
	groups := make(map[string]groupAvailability)
	workers := make(map[string]int64)
	paths := make(map[string][]egress.Advertisement)
	for _, node := range nodes {
		if _, known := workers[node.WorkerID]; !known {
			workers[node.WorkerID] = int64(node.MaxSlots)
			var workerPaths []egress.Advertisement
			if err := json.Unmarshal(node.Advertisements, &workerPaths); err != nil {
				return nil, nil, err
			}
			paths[node.WorkerID] = workerPaths
		}
		if workers[node.WorkerID] == 0 {
			continue
		}
		match := queries.HarvestV2NetworkNode{Profile: node.Profile, PathID: node.PathID, Region: node.Region}
		path, usable := readyPath(paths[node.WorkerID], match, now)
		if !usable {
			continue
		}
		slots := int64(path.Capacity)
		if path.State == "degraded" {
			slots = min(slots, 1)
		}
		available := max(0, slots)
		current := groups[node.EgressGroup]
		groups[node.EgressGroup] = groupAvailability{worker: node.WorkerID, slots: min(workers[node.WorkerID], current.slots+available)}
	}
	return groups, workers, nil
}

type estimatedPath struct {
	capacity EgressCapacity
	worker   string
}

func allocateWorkerSlots(candidates []estimatedPath, free map[string]int64) []EgressCapacity {
	// Allocate each physical Worker slot at most once. The marginal throughput
	// calculation avoids parking extra slots in a rate-saturated egress group.
	slices.SortFunc(candidates, func(a, b estimatedPath) int {
		if order := strings.Compare(a.worker, b.worker); order != 0 {
			return order
		}
		return strings.Compare(a.capacity.Group, b.capacity.Group)
	})
	output := make([]EgressCapacity, 0, len(candidates))
	for start := 0; start < len(candidates); {
		worker := candidates[start].worker
		end := start + 1
		for end < len(candidates) && candidates[end].worker == worker {
			end++
		}
		paths := candidates[start:end]
		assigned := make([]int64, len(paths))
		for range free[worker] {
			best, marginal := -1, 0.0
			for i, path := range paths {
				if assigned[i] >= path.capacity.AvailableSlots {
					continue
				}
				gain := projectedRate(path.capacity, assigned[i]+1) - projectedRate(path.capacity, assigned[i])
				if gain > marginal {
					best, marginal = i, gain
				}
			}
			if best == -1 {
				break
			}
			assigned[best]++
		}
		for i, path := range paths {
			if assigned[i] > 0 {
				path.capacity.AvailableSlots = assigned[i]
				output = append(output, path.capacity)
			}
		}
		start = end
	}
	return output
}

func projectedRate(path EgressCapacity, slots int64) float64 {
	latency := path.RecentLatency
	if latency == 0 {
		latency = path.FallbackLatency
	}
	return min(float64(slots)/latency.Seconds(), float64(path.Limit.Requests)/path.Limit.Window.Seconds())
}
