package center

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/database/queries"
	"github.com/librecosta/harvest/internal/egress"
	"github.com/librecosta/harvest/internal/network"
	"github.com/librecosta/harvest/internal/protocol"
	"github.com/librecosta/harvest/internal/provider"
	"github.com/librecosta/harvest/internal/registry"
)

var nativeBudgetConfig = flag.String("v2-budget-config", "", "explicit dedicated PostgreSQL fixture for the shared budget test")

func TestNativeV2SharedDailyBudget(t *testing.T) {
	if *nativeBudgetConfig == "" {
		t.Skip("requires a migrated disposable PostgreSQL 18 budget fixture")
	}
	cfg, err := config.LoadV2Center(*nativeBudgetConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("budget fixture requires a dedicated loopback *_native_test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pool, err := database.Open(ctx, cfg.Database)
	must(err)
	defer pool.Close()
	must(database.CheckSchema(ctx, pool))
	q := queries.New(pool)
	now, err := q.CollectionClock(ctx)
	must(err)
	slot := now.UTC().Truncate(time.Hour)
	if slot.Add(time.Hour).Sub(now) < 5*time.Second {
		t.Skip("requires time to execute before the current Players or daily budget window closes")
	}

	const sourceToken = "fixture-budget-source-0123456789-secret"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sourceToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"app_ids":["4201","4202"]}`)
	}))
	defer upstream.Close()
	cfg.Auth.SourceKeys = []config.V2Credential{{Name: "budget-source", Origin: upstream.URL, Token: sourceToken}}
	type fixtureWorker struct {
		name, group, token string
		boot               uuid.UUID
	}
	first := fixtureWorker{"budget-worker-a", "budget-egress-a", "fixture-budget-worker-a-0123456789-secret", uuid.NewV7()}
	second := fixtureWorker{"budget-worker-b", "budget-egress-b", "fixture-budget-worker-b-0123456789-secret", uuid.NewV7()}
	for _, worker := range []fixtureWorker{first, second} {
		cfg.Auth.Workers = append(cfg.Auth.Workers, config.V2Credential{Name: worker.name, Token: worker.token})
	}
	a := newAPI(pool, cfg.Auth)
	app := fiber.New(fiber.Config{JSONEncoder: func(value any) ([]byte, error) { return json.Marshal(value) }})
	app.Use(func(c fiber.Ctx) error { c.SetContext(ctx); return c.Next() })
	a.register(app, func(context.Context) bool { return true })
	post := func(worker fixtureWorker, path string, input, output any) {
		t.Helper()
		body, err := json.Marshal(input)
		must(err)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+worker.token)
		reply, err := app.Test(req)
		must(err)
		defer reply.Body.Close()
		if reply.StatusCode != http.StatusOK {
			response, _ := io.ReadAll(io.LimitReader(reply.Body, 1024))
			t.Fatalf("%s from %s returned %d: %s", path, worker.name, reply.StatusCode, response)
		}
		must(json.UnmarshalRead(reply.Body, output))
	}

	owner, err := a.registry.Register(ctx, registry.Registration{ProductKey: "budget-fixture", Provider: "steam", Enabled: true,
		Endpoint: upstream.URL, CredentialRef: "budget-source"})
	must(err)
	missedSlots := slot.Add(-24 * time.Hour)
	plan, err := a.collection.SavePlan(ctx, uuid.Nil(), 0, collection.PlanSpec{Provider: "steam", Kind: "steam.players", Enabled: true,
		Schedule: collection.ScheduleSpec{Type: collection.FixedInterval, TimeZone: "UTC", Anchor: missedSlots, IntervalSeconds: 3600},
		Scopes:   []collection.Scope{{}}})
	must(err)
	// Simulate a Center that has been offline since its day-old saved deadline.
	_, err = pool.Exec(ctx, `UPDATE harvest_v2.collection_plans SET next_slot_at = $1 WHERE id = $2`, missedSlots, plan.ID)
	must(err)
	must(a.collection.Tick(ctx))
	history, err := a.collection.RunHistory(ctx, collection.RunHistoryFilter{Plan: plan.ID.String(), Limit: 5})
	must(err)
	runs := history.Items
	if len(runs) != 1 || runs[0].SlotAt == nil || !runs[0].SlotAt.Equal(slot) || runs[0].WorkCount != 2 {
		t.Fatalf("expected only the current two-AppID Players slot: %+v", runs)
	}
	run := runs[0]
	account, err := a.network.SaveAccount(ctx, network.AccountSpec{ID: "budget-shared-daily", DailyLimit: 1, Enabled: true}, 0)
	must(err)
	for _, worker := range []fixtureWorker{first, second} {
		_, err := a.network.SaveWorker(ctx, network.WorkerSpec{ID: worker.name, MaxSlots: 1, Enabled: true}, 0)
		must(err)
		_, err = a.network.SaveNode(ctx, network.NodeSpec{Worker: worker.name, Profile: "direct-cn", PathID: egress.Direct,
			Region: "US", EgressSet: "INTL", EgressGroup: worker.group, Enabled: true}, 0)
		must(err)
		_, err = a.network.SavePolicy(ctx, network.PolicySpec{EgressGroup: worker.group, Class: provider.SteamWebAPI,
			WindowSeconds: 3600, Requests: 10, Burst: 1, Concurrency: 1, TimeoutSeconds: 5, MaxAttempts: 1,
			CooldownSeconds: 10, Account: account.ID, Enabled: true}, 0)
		must(err)
		var heartbeat protocol.HeartbeatResponse
		post(worker, protocol.HeartbeatPath, protocol.HeartbeatRequest{Version: protocol.Version, BootID: worker.boot,
			Paths: []egress.Advertisement{{Profile: "direct-cn", ID: egress.Direct, Mode: egress.Direct, Kind: egress.Direct,
				Region: "us", State: "healthy", Capacity: 1}}}, &heartbeat)
		if heartbeat.AuthorizedUntil.IsZero() {
			t.Fatalf("Worker %s was not authorized", worker.name)
		}
	}
	claim := func(worker fixtureWorker) []protocol.Assignment {
		t.Helper()
		var response protocol.ClaimResponse
		post(worker, protocol.ClaimPath, protocol.ClaimRequest{Version: protocol.Version, BootID: worker.boot, Slots: 1}, &response)
		return response.Work
	}
	allowed := claim(first)
	if len(allowed) != 1 || allowed[0].Group != first.group || allowed[0].Requests != 1 {
		t.Fatalf("first egress group did not reserve the shared daily allowance: %+v", allowed)
	}
	// Changing the charged account must not open another allowance for
	// the same route while a reservation or its daily charge is outstanding.
	detach := func() {
		t.Helper()
		policy := network.PolicySpec{EgressGroup: first.group, Class: provider.SteamWebAPI,
			WindowSeconds: 3600, Requests: 10, Burst: 1, Concurrency: 1, TimeoutSeconds: 5, MaxAttempts: 1,
			CooldownSeconds: 10, Enabled: true}
		if _, err := a.network.SavePolicy(ctx, policy, 1); !errors.Is(err, network.ErrConflict) {
			t.Fatalf("detached a charged policy: %v", err)
		}
	}
	detach()
	assignment := allowed[0]
	work := assignment.Work
	result, err := provider.Collect(ctx, provider.Request{Provider: work.Provider, Kind: work.Kind, Key: work.CanonicalSourceKey,
		Scope: provider.Conditions(work.Scope)}, playersFixture{})
	must(err)
	result.EgressRegion = "us"
	var submitted protocol.ResultsResponse
	post(first, protocol.ResultsPath, protocol.ResultsRequest{Version: protocol.Version, BootID: first.boot, Results: []protocol.Submission{{
		Lease: work.LeaseToken, AllowanceID: assignment.AllowanceID, Result: result, Requests: 1, LatencyMillis: 5,
	}}}, &submitted)
	if len(submitted.Receipts) != 1 || submitted.Receipts[0].Status != "accepted" {
		t.Fatalf("first egress group did not settle the spent request: %+v", submitted)
	}
	detach()
	if unexpected := claim(second); len(unexpected) != 0 {
		t.Fatalf("second egress group bypassed the shared daily limit: %+v", unexpected)
	}
	var pendingID uuid.UUID
	var state string
	var attempts, generation int64
	var noLease bool
	must(pool.QueryRow(ctx, `SELECT id, state, attempts, lease_generation, lease_id IS NULL
		FROM harvest_v2.run_items WHERE run_id = $1 AND id <> $2`, run.ID, work.ID).Scan(&pendingID, &state, &attempts, &generation, &noLease))
	if state != "pending" || attempts != 0 || generation != 0 || !noLease {
		t.Fatalf("budget refusal altered waiting Work: state=%s attempts=%d generation=%d lease_absent=%t", state, attempts, generation, noLease)
	}
	req := httptest.NewRequest(http.MethodGet, "/internal/v2/management/runs/"+run.ID.String()+"/capacity", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Auth.Operators[0].Token)
	response, err := app.Test(req)
	must(err)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
		t.Fatalf("capacity returned %d: %s", response.StatusCode, body)
	}
	var capacity struct {
		RequestClass    string   `json:"request_class"`
		Demand          int64    `json:"demand"`
		RemainingNS     int64    `json:"remaining_ns"`
		WindowCapacity  int64    `json:"window_capacity"`
		Deficit         int64    `json:"deficit"`
		LimitingFactors []string `json:"limiting_factors"`
	}
	must(json.UnmarshalRead(response.Body, &capacity))
	if capacity.RequestClass != provider.SteamWebAPI || capacity.Demand != 1 || capacity.WindowCapacity != 0 ||
		capacity.Deficit != 1 || capacity.RemainingNS <= 0 || !slices.Contains(capacity.LimitingFactors, "daily_budget") {
		t.Fatalf("capacity did not reflect the exhausted shared daily budget: %+v", capacity)
	}
	must(a.collection.Tick(ctx))
	history, err = a.collection.RunHistory(ctx, collection.RunHistoryFilter{Plan: plan.ID.String(), Limit: 5})
	must(err)
	runs = history.Items
	if len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("budget exhaustion backfilled Players Runs: %+v", runs)
	}
	account.DailyLimit = 2
	_, err = a.network.SaveAccount(ctx, account.AccountSpec, account.Revision)
	must(err)
	retry := claim(second)
	if len(retry) != 1 || retry[0].Group != second.group || retry[0].Work.ID != pendingID {
		t.Fatalf("raising the daily limit did not release the same pending Work to the second group: %+v", retry)
	}

	// One closed and one outstanding Web API grant exhaust the same account
	// for Storefront, even though its own group and class have idle capacity.
	store, err := a.network.SavePolicy(ctx, network.PolicySpec{EgressGroup: first.group, Class: provider.SteamStorefront,
		WindowSeconds: 60, Requests: 30, Burst: 2, Concurrency: 1, TimeoutSeconds: 20, MaxAttempts: 2,
		RetrySeconds: 30, CooldownSeconds: 300, Enabled: true}, 0)
	must(err)
	store.Account = account.ID
	_, err = a.network.SavePolicy(ctx, store.PolicySpec, store.Revision)
	must(err)
	_, err = a.collection.RequestCollection(ctx, owner.ID, "steam", collection.RequestSpec{
		Execution: "prefill", SourceKeys: []string{"4201"}})
	must(err)
	if len(claim(first)) != 0 {
		t.Fatal("Storefront bypassed the shared Web API charges")
	}
	// The second Worker returns a completely unused reservation.
	post(second, protocol.ResultsPath, protocol.ResultsRequest{Version: protocol.Version, BootID: second.boot, Results: []protocol.Submission{{
		Lease: retry[0].Work.LeaseToken, AllowanceID: retry[0].AllowanceID, Deferred: true,
	}}}, &submitted)
	if resumed := claim(first); len(resumed) != 1 || resumed[0].Work.Kind != "steam.details" {
		t.Fatal("unused capacity did not return to prefill", resumed)
	}
}
