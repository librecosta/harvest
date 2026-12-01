package network

import (
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"time"
)

// CapacityLimit combines a configured request rate with the remaining budgets
// available to this estimate before their next accounting reset. A nil balance
// means that budget is unlimited. Zero is an exhausted budget.
type CapacityLimit struct {
	Requests        int64
	Window          time.Duration
	WindowRemaining *int64
	WindowReset     *time.Duration
	DailyRemaining  *int64
	DailyReset      *time.Duration
	DailyRequests   int64
}

// EgressCapacity describes one physical egress group's available slots after
// worker, regional, and health filtering. Groups referencing the same upstream
// account share its configured rate and remaining balances.
type EgressCapacity struct {
	Group           string
	Account         string
	AvailableSlots  int64
	RecentLatency   time.Duration
	FallbackLatency time.Duration
	Limit           CapacityLimit
}

type CapacityInput struct {
	RequestClass string
	Demand       int64
	RetryReserve int64
	Remaining    time.Duration
	Egress       []EgressCapacity
	Accounts     map[string]CapacityLimit
	ClassLimit   CapacityLimit
}

type CapacityEstimate struct {
	RequestClass    string
	Demand          int64
	RetryReserve    int64
	Remaining       time.Duration
	WindowCapacity  int64
	Deficit         int64
	Estimated       bool
	ProjectedTime   *time.Duration
	NominalTime     *time.Duration
	LimitingFactors []string
}

const maxCapacity = int64(1<<63 - 1)

type capacityModel struct {
	egress   []EgressCapacity
	accounts map[string]CapacityLimit
	class    CapacityLimit
}

// EstimateCapacity predicts nominal upstream requests for one class under a
// fixed availability snapshot. ProjectedTime requires enough capacity within
// Remaining; NominalTime extrapolates the same rates without finite balances.
// Both use smoothed rates and the supplied response durations.
func EstimateCapacity(in CapacityInput) (CapacityEstimate, error) {
	if in.RequestClass == "" || in.Demand < 0 || in.RetryReserve < 0 || in.Demand > maxCapacity-in.RetryReserve ||
		in.Remaining < 0 || !in.ClassLimit.valid() {
		return CapacityEstimate{}, errors.New("invalid capacity input")
	}
	for account, limit := range in.Accounts {
		if account == "" || !limit.valid() {
			return CapacityEstimate{}, errors.New("invalid capacity account limit")
		}
	}
	model := capacityModel{accounts: in.Accounts, class: in.ClassLimit}
	seen := make(map[string]EgressCapacity, len(in.Egress))
	result := CapacityEstimate{RequestClass: in.RequestClass, Demand: in.Demand, RetryReserve: in.RetryReserve, Remaining: in.Remaining}
	for _, egress := range in.Egress {
		if egress.Group == "" || egress.AvailableSlots < 0 || egress.RecentLatency < 0 || egress.FallbackLatency < 0 ||
			egress.Limit.Requests <= 0 || !egress.Limit.valid() {
			return CapacityEstimate{}, errors.New("invalid capacity egress group")
		}
		if previous, exists := seen[egress.Group]; exists {
			if !sameEgressCapacity(previous, egress) {
				return CapacityEstimate{}, fmt.Errorf("conflicting capacity for egress group %q", egress.Group)
			}
			continue
		}
		seen[egress.Group] = egress
		if _, exists := in.Accounts[egress.Account]; egress.Account != "" && !exists {
			return CapacityEstimate{}, fmt.Errorf("missing capacity limit for account %q", egress.Account)
		}
		if egress.AvailableSlots == 0 {
			continue
		}
		if egress.RecentLatency == 0 {
			if egress.FallbackLatency == 0 {
				return CapacityEstimate{}, fmt.Errorf("missing latency estimate for egress group %q", egress.Group)
			}
			egress.RecentLatency = egress.FallbackLatency
			result.Estimated = true
		}
		model.egress = append(model.egress, egress)
	}

	factors := make(map[string]struct{})
	needed := in.Demand + in.RetryReserve
	result.WindowCapacity = model.capacityAt(in.Remaining, true, factors)
	result.Deficit = max(0, needed-result.WindowCapacity)
	if result.Deficit == 0 {
		result.ProjectedTime = model.timeFor(needed, in.Remaining, true)
	}
	result.NominalTime = model.timeFor(needed, time.Duration(maxCapacity), false)
	if len(model.egress) == 0 {
		factors["no_available_egress"] = struct{}{}
	}
	if result.NominalTime != nil && *result.NominalTime > in.Remaining {
		factors["remaining_run_window"] = struct{}{}
	}
	result.LimitingFactors = slices.Sorted(maps.Keys(factors))
	if result.LimitingFactors == nil {
		result.LimitingFactors = []string{}
	}
	return result, nil
}

func (l CapacityLimit) valid() bool {
	return l.Requests >= 0 && l.Window >= 0 && (l.Requests == 0) == (l.Window == 0) &&
		(l.WindowRemaining == nil || *l.WindowRemaining >= 0) && (l.DailyRemaining == nil || *l.DailyRemaining >= 0) &&
		(l.WindowReset == nil || l.WindowRemaining != nil && l.Window > 0 && *l.WindowReset >= 0 && *l.WindowReset <= l.Window) &&
		(l.DailyReset == nil || l.DailyRemaining != nil && l.DailyRequests > 0 && *l.DailyReset >= 0 && *l.DailyReset <= 24*time.Hour)
}

func sameEgressCapacity(a, b EgressCapacity) bool {
	return a.Group == b.Group && a.Account == b.Account && a.AvailableSlots == b.AvailableSlots &&
		a.RecentLatency == b.RecentLatency && a.FallbackLatency == b.FallbackLatency &&
		a.Limit.Requests == b.Limit.Requests && a.Limit.Window == b.Limit.Window &&
		a.Limit.DailyRequests == b.Limit.DailyRequests && sameBalance(a.Limit.WindowRemaining, b.Limit.WindowRemaining) &&
		sameBalance(a.Limit.DailyRemaining, b.Limit.DailyRemaining) && sameReset(a.Limit.WindowReset, b.Limit.WindowReset) &&
		sameReset(a.Limit.DailyReset, b.Limit.DailyReset)
}

func sameBalance(a, b *int64) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func sameReset(a, b *time.Duration) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func (m capacityModel) capacityAt(elapsed time.Duration, balances bool, factors map[string]struct{}) int64 {
	byAccount := make(map[string]int64, len(m.accounts))
	var total int64
	for _, egress := range m.egress {
		concurrency := rateCapacity(egress.AvailableSlots, egress.RecentLatency, elapsed)
		requests := egress.Limit.capacityAt(concurrency, elapsed, balances, factors, "egress_rate")
		if factors != nil && concurrency < rateCapacity(egress.Limit.Requests, egress.Limit.Window, elapsed) {
			factors["available_concurrency"] = struct{}{}
		}
		if egress.Account == "" {
			total = addCapacity(total, requests)
		} else {
			byAccount[egress.Account] = addCapacity(byAccount[egress.Account], requests)
		}
	}
	for account, requests := range byAccount {
		total = addCapacity(total, m.accounts[account].capacityAt(requests, elapsed, balances, factors, "shared_account_rate"))
	}
	return m.class.capacityAt(total, elapsed, balances, factors, "shared_class_rate")
}

func (l CapacityLimit) capacityAt(count int64, elapsed time.Duration, balances bool, factors map[string]struct{}, rateFactor string) int64 {
	if l.Requests > 0 {
		count = constrainCapacity(count, rateCapacity(l.Requests, l.Window, elapsed), factors, rateFactor)
	}
	if balances && l.WindowRemaining != nil {
		available := *l.WindowRemaining
		if l.WindowReset != nil {
			// Pace the current and subsequent windows independently. An exhausted
			// current balance adds no capacity until its actual reset.
			current := rateCapacity(l.Requests, l.Window, min(elapsed, *l.WindowReset))
			later := rateCapacity(l.Requests, l.Window, max(0, elapsed-*l.WindowReset))
			available = addCapacity(min(available, current), later)
		}
		count = constrainCapacity(count, available, factors, "window_budget")
	}
	if balances && l.DailyRemaining != nil {
		available := *l.DailyRemaining
		if l.DailyReset != nil && elapsed > *l.DailyReset {
			days := 1 + int64((elapsed-*l.DailyReset-1)/(24*time.Hour))
			if days > (maxCapacity-available)/l.DailyRequests {
				available = maxCapacity
			} else {
				available += days * l.DailyRequests
			}
		}
		count = constrainCapacity(count, available, factors, "daily_budget")
	}
	return count
}

func (m capacityModel) timeFor(needed int64, end time.Duration, balances bool) *time.Duration {
	if m.capacityAt(end, balances, nil) < needed {
		return nil
	}
	var start time.Duration
	for start < end {
		middle := start + (end-start)/2
		if m.capacityAt(middle, balances, nil) >= needed {
			end = middle
		} else {
			start = middle + 1
		}
	}
	return &start
}

func constrainCapacity(count, limit int64, factors map[string]struct{}, factor string) int64 {
	if limit < count && factors != nil {
		factors[factor] = struct{}{}
	}
	return min(count, limit)
}

func rateCapacity(requests int64, window, elapsed time.Duration) int64 {
	hi, lo := bits.Mul64(uint64(requests), uint64(elapsed))
	if hi >= uint64(window) {
		return maxCapacity
	}
	count, _ := bits.Div64(hi, lo, uint64(window))
	return int64(min(count, uint64(maxCapacity)))
}

func addCapacity(a, b int64) int64 { return a + min(b, maxCapacity-a) }
