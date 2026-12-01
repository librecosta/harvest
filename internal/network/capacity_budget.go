package network

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

// CapacityBudget describes one policy's current accounting limits. Readiness
// and regional compatibility come from live Worker nodes separately.
type CapacityBudget struct {
	Group     CapacityLimit
	AccountID string
	Account   *CapacityLimit
	FreeSlots int64
	Cooling   bool
}

// BudgetForCapacity reads the live balances used by the nominal estimator.
// Reservation uses the same accounting rules and rechecks them under its locks.
func (s *Service) BudgetForCapacity(ctx context.Context, group, class string) (CapacityBudget, error) {
	if !label(group) || !validClass(class) {
		return CapacityBudget{}, ErrInvalid
	}
	var result CapacityBudget
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		policy, err := q.LockNetworkPolicy(ctx, v2queries.LockNetworkPolicyParams{EgressGroup: group, Class: class})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !policy.Enabled {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		var account v2queries.HarvestV2NetworkAccount
		if policy.AccountID != nil {
			account, err = q.LockNetworkAccount(ctx, *policy.AccountID)
			if err != nil {
				return err
			}
		}
		now, err := q.CollectionClock(ctx)
		if err != nil {
			return err
		}
		result, err = capacityBudget(ctx, q, policy, account, now)
		return err
	})
	return result, err
}

func capacityBudget(ctx context.Context, q *v2queries.Queries, policy v2queries.HarvestV2NetworkPolicy,
	account v2queries.HarvestV2NetworkAccount, now time.Time) (CapacityBudget, error) {
	start, end := fixedWindow(now, policy.WindowSeconds)
	usage, err := q.NetworkGroupUsage(ctx, v2queries.NetworkGroupUsageParams{EgressGroup: policy.EgressGroup, Class: policy.Class, AsOf: now, WindowStart: start})
	if err != nil {
		return CapacityBudget{}, err
	}
	remaining := max(0, int64(policy.Requests)-usage.Booked)
	reset := end.Sub(now)
	result := CapacityBudget{Group: CapacityLimit{Requests: int64(policy.Requests), Window: end.Sub(start), WindowRemaining: &remaining, WindowReset: &reset},
		FreeSlots: max(0, int64(policy.Concurrency)-usage.Active), Cooling: cooling(policy.CooldownUntil, now)}
	if policy.AccountID != nil {
		accountLimit, err := accountCapacityLimit(ctx, q, account, now)
		if err != nil {
			return CapacityBudget{}, err
		}
		result.AccountID, result.Account = account.ID, &accountLimit
		result.Cooling = result.Cooling || cooling(account.CooldownUntil, now)
		if !account.Enabled {
			result.FreeSlots = 0
		}
	}
	if result.Cooling {
		result.FreeSlots = 0
	}
	return result, nil
}

func accountCapacityLimit(ctx context.Context, q *v2queries.Queries, account v2queries.HarvestV2NetworkAccount, now time.Time) (CapacityLimit, error) {
	limit := CapacityLimit{Requests: int64(account.Requests), Window: time.Duration(account.WindowSeconds) * time.Second, DailyRequests: int64(account.DailyLimit)}
	for _, window := range []struct {
		seconds, limit int32
		remaining      **int64
		reset          **time.Duration
	}{{account.WindowSeconds, account.Requests, &limit.WindowRemaining, &limit.WindowReset}, {86400, account.DailyLimit, &limit.DailyRemaining, &limit.DailyReset}} {
		if window.limit == 0 {
			continue
		}
		start, end := fixedWindow(now, window.seconds)
		used, err := q.NetworkAccountUsage(ctx, v2queries.NetworkAccountUsageParams{AccountID: &account.ID, WindowStart: start})
		if err != nil {
			return CapacityLimit{}, err
		}
		remaining := max(0, int64(window.limit)-used)
		reset := end.Sub(now)
		*window.remaining = &remaining
		*window.reset = &reset
	}
	return limit, nil
}
