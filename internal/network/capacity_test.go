package network

import (
	"slices"
	"testing"
	"time"
)

func TestPlayersCapacityUsesMeasuredLatency(t *testing.T) {
	input := CapacityInput{
		RequestClass: "steam_web_api", Demand: 31, Remaining: time.Hour,
		Egress: []EgressCapacity{{Group: "one-ip", AvailableSlots: 1, RecentLatency: 5 * time.Second,
			FallbackLatency: 10 * time.Second, Limit: CapacityLimit{Requests: 30, Window: time.Minute}}},
	}
	checkCapacity(t, input, 720, 0, 155*time.Second, 155*time.Second, false, "available_concurrency")
	input.Demand = 1_000
	checkCapacity(t, input, 720, 280, -1, 5_000*time.Second, false, "available_concurrency", "remaining_run_window")
	input.Egress[0].RecentLatency = 0
	checkCapacity(t, input, 360, 640, -1, 10_000*time.Second, true, "remaining_run_window")
}

func TestCapacityDeduplicatesEgressAndAppliesSharedAccounts(t *testing.T) {
	limit := CapacityLimit{Requests: 30, Window: time.Minute}
	input := CapacityInput{
		RequestClass: "steam_web_api", Demand: 100, RetryReserve: 10, Remaining: time.Minute,
		Egress: []EgressCapacity{
			{Group: "shared-ip", Account: "one-key", AvailableSlots: 1, RecentLatency: time.Second, Limit: limit},
			{Group: "shared-ip", Account: "one-key", AvailableSlots: 1, RecentLatency: time.Second, Limit: limit},
			{Group: "other-ip", Account: "one-key", AvailableSlots: 1, RecentLatency: time.Second, Limit: limit},
			{Group: "independent-ip", Account: "another-key", AvailableSlots: 1, RecentLatency: time.Second, Limit: limit},
			{Group: "offline-ip", AvailableSlots: 0, Limit: limit},
		},
		Accounts: map[string]CapacityLimit{
			"one-key":     {Requests: 50, Window: time.Minute, WindowRemaining: capacityCount(35), DailyRemaining: capacityCount(20)},
			"another-key": {},
		},
	}
	checkCapacity(t, input, 50, 60, -1, 82_800*time.Millisecond, false, "shared_account_rate", "window_budget", "daily_budget")

	input.Accounts["one-key"] = CapacityLimit{}
	input.Demand, input.RetryReserve = 80, 0
	checkCapacity(t, input, 90, 0, 54*time.Second, 54*time.Second, false, "egress_rate")

	input.ClassLimit = CapacityLimit{Requests: 100, Window: 2 * time.Minute, WindowRemaining: capacityCount(40)}
	checkCapacity(t, input, 40, 40, -1, 96*time.Second, false, "shared_class_rate", "window_budget")

	input.Egress[1].AvailableSlots = 2
	if _, err := EstimateCapacity(input); err == nil {
		t.Fatal("allowed conflicting capacities for the same egress group")
	}
}

func TestPlayersCapacityWithOptionalDailyBalance(t *testing.T) {
	input := CapacityInput{
		RequestClass: "steam_web_api", Demand: 31 * 24, Remaining: 24 * time.Hour,
		Egress: []EgressCapacity{{Group: "fixture-ip", Account: "fixture-account", AvailableSlots: 1,
			RecentLatency: time.Second, Limit: CapacityLimit{Requests: 30, Window: time.Minute}}},
		Accounts: map[string]CapacityLimit{"fixture-account": {DailyRemaining: capacityCount(100)}},
	}
	checkCapacity(t, input, 100, 644, -1, 1_488*time.Second, false, "daily_budget")
	input.Accounts["fixture-account"] = CapacityLimit{DailyRemaining: capacityCount(0)}
	checkCapacity(t, input, 0, 744, -1, 1_488*time.Second, false, "daily_budget")
	input.Accounts["fixture-account"] = CapacityLimit{}
	checkCapacity(t, input, 43_200, 0, 1_488*time.Second, 1_488*time.Second, false, "egress_rate")
}

func TestCapacityUnavailableAndInvalid(t *testing.T) {
	input := CapacityInput{RequestClass: "steam_web_api", Demand: 31, Remaining: time.Hour}
	checkCapacity(t, input, 0, 31, -1, -1, false, "no_available_egress")
	input.Egress = []EgressCapacity{{Group: "no-latency", AvailableSlots: 1, Limit: CapacityLimit{Requests: 30, Window: time.Minute}}}
	if _, err := EstimateCapacity(input); err == nil {
		t.Fatal("accepted available worker slots without a measured or fallback duration")
	}
	input.Egress[0].FallbackLatency = time.Second
	input.Egress[0].Account = "missing-account"
	if _, err := EstimateCapacity(input); err == nil {
		t.Fatal("accepted an unknown shared account as unlimited")
	}
	input.Egress[0].Account = ""
	input.ClassLimit = CapacityLimit{DailyRemaining: capacityCount(-1)}
	if _, err := EstimateCapacity(input); err == nil {
		t.Fatal("accepted a negative quota")
	}
}

func TestCapacityArithmeticDoesNotOverflow(t *testing.T) {
	input := CapacityInput{
		RequestClass: "large", Demand: maxCapacity, Remaining: time.Hour,
		Egress: []EgressCapacity{{Group: "one", AvailableSlots: maxCapacity, RecentLatency: time.Nanosecond,
			Limit: CapacityLimit{Requests: maxCapacity, Window: time.Nanosecond}}},
	}
	checkCapacity(t, input, maxCapacity, 0, time.Nanosecond, time.Nanosecond, false)
	input.RetryReserve = 1
	if _, err := EstimateCapacity(input); err == nil {
		t.Fatal("accepted an overflowing demand")
	}
}

func TestCapacityProjectsSubsequentFixedWindows(t *testing.T) {
	reset := 5 * time.Minute
	input := CapacityInput{RequestClass: "steam_web_api", Demand: 1000, Remaining: time.Hour,
		Egress: []EgressCapacity{{Group: "hk", AvailableSlots: 1, RecentLatency: time.Second,
			Limit: CapacityLimit{Requests: 180, Window: 5 * time.Minute, WindowRemaining: capacityCount(0), WindowReset: &reset}}}}
	out, err := EstimateCapacity(input)
	if err != nil || out.WindowCapacity != 1980 || out.Deficit != 0 {
		t.Fatalf("expected eleven future windows after the exhausted one: %+v, %v", out, err)
	}
	input.Remaining = 4 * time.Minute
	out, err = EstimateCapacity(input)
	if err != nil || out.WindowCapacity != 0 || out.Deficit != 1000 {
		t.Fatalf("capacity cannot borrow requests from the next window prematurely: %+v, %v", out, err)
	}
}

func TestCapacityProjectsSharedDailyReset(t *testing.T) {
	reset := 30 * time.Minute
	input := CapacityInput{RequestClass: "steam_web_api", Demand: 100, Remaining: time.Hour,
		Egress: []EgressCapacity{{Group: "hk", Account: "shared", AvailableSlots: 1, RecentLatency: time.Second,
			Limit: CapacityLimit{Requests: 60, Window: time.Minute}}},
		Accounts: map[string]CapacityLimit{"shared": {DailyRequests: 100, DailyRemaining: capacityCount(0), DailyReset: &reset}}}
	out, err := EstimateCapacity(input)
	if err != nil || out.WindowCapacity != 100 || out.Deficit != 0 {
		t.Fatalf("the next UTC day should replenish shared allowance: %+v, %v", out, err)
	}
	input.Remaining = reset
	out, err = EstimateCapacity(input)
	if err != nil || out.WindowCapacity != 0 {
		t.Fatalf("the shared account replenishes after the reset: %+v, %v", out, err)
	}
}

func capacityCount(n int64) *int64 { return &n }

func checkCapacity(t *testing.T, in CapacityInput, capacity, deficit int64, projected, nominal time.Duration, estimated bool, factors ...string) {
	t.Helper()
	result, err := EstimateCapacity(in)
	if err != nil {
		t.Fatal(err)
	}
	if result.WindowCapacity != capacity || result.Deficit != deficit || result.Estimated != estimated {
		t.Fatalf("got capacity %d, deficit %d, estimated %t; want %d, %d, %t", result.WindowCapacity, result.Deficit, result.Estimated, capacity, deficit, estimated)
	}
	if !matchesDuration(result.ProjectedTime, projected) || !matchesDuration(result.NominalTime, nominal) {
		t.Fatalf("got projected %v, nominal %v; want %v, %v", durationOrMissing(result.ProjectedTime), durationOrMissing(result.NominalTime), projected, nominal)
	}
	for _, factor := range factors {
		if !slices.Contains(result.LimitingFactors, factor) {
			t.Errorf("missing factor %q in %v", factor, result.LimitingFactors)
		}
	}
}

func matchesDuration(got *time.Duration, want time.Duration) bool {
	return durationOrMissing(got) == want
}

func durationOrMissing(value *time.Duration) time.Duration {
	if value == nil {
		return -1
	}
	return *value
}
