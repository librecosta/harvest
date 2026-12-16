package center

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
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
)

func TestNativeSourceRouting(t *testing.T) {
	if *nativeConfig == "" {
		t.Skip("requires a fresh migrated PostgreSQL fixture")
	}
	cfg, err := config.LoadV2Center(*nativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("requires a disposable loopback database")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pool, err := database.Open(ctx, cfg.Database)
	must(err)
	defer pool.Close()
	type path struct {
		worker, group, region, set, token string
		boot                              uuid.UUID
	}
	cn := path{"fixture-route-cn", "route-physical-cn", "CN", "CN", "fixture-test-routing-cn-0123456789012345", uuid.NewV7()}
	us := path{"fixture-route-us", "route-physical-us", "US", "INTL", "fixture-test-routing-us-0123456789012345", uuid.NewV7()}
	hk := path{"fixture-route-hk", "route-physical-hk", "HK", "INTL", "fixture-test-routing-hk-0123456789012345", uuid.NewV7()}
	for _, p := range []path{cn, us, hk} {
		cfg.Auth.Workers = append(cfg.Auth.Workers, config.V2Credential{Name: p.worker, Token: p.token})
	}
	a := newAPI(pool, cfg.Auth)
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error { c.SetContext(ctx); return c.Next() })
	a.register(app, func(_ context.Context) bool { return true })

	post := func(p path, endpoint string, input, result any) {
		t.Helper()
		body, err := json.Marshal(input)
		must(err)
		req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+p.token)
		got, err := app.Test(req)
		must(err)
		defer got.Body.Close()
		if got.StatusCode != 200 {
			t.Fatalf("%s for %s returned %d", endpoint, p.worker, got.StatusCode)
		}
		must(json.UnmarshalRead(got.Body, result))
	}
	enable := func(p path) {
		t.Helper()
		_, err := a.network.SaveWorker(ctx, network.WorkerSpec{ID: p.worker, MaxSlots: 1, Enabled: true}, 0)
		must(err)
		_, err = a.network.SaveNode(ctx, network.NodeSpec{Worker: p.worker, Profile: "fixture-egress", PathID: egress.Direct, Region: p.region, EgressSet: p.set, EgressGroup: p.group, Enabled: true}, 0)
		must(err)
		for _, class := range []string{provider.WebHTTP, provider.SteamStorefront} {
			_, err := a.network.SavePolicy(ctx, network.PolicySpec{EgressGroup: p.group, Class: class, WindowSeconds: 60, Requests: 120, Burst: 12, Concurrency: 1,
				MaxAttempts: 2, TimeoutSeconds: 120, RetrySeconds: 1, CooldownSeconds: 20, Enabled: true}, 0)
			must(err)
		}
		var heartbeat protocol.HeartbeatResponse
		post(p, protocol.HeartbeatPath, protocol.HeartbeatRequest{Version: protocol.Version, BootID: p.boot,
			Paths: []egress.Advertisement{{Profile: "fixture-egress", ID: egress.Direct, Kind: egress.Direct, Mode: egress.Direct, Region: strings.ToLower(p.region), State: "healthy", Capacity: 1}}}, &heartbeat)
		if heartbeat.AuthorizedUntil.IsZero() {
			t.Fatal("Worker authorization missing")
		}
	}
	claim := func(p path) []protocol.Assignment {
		t.Helper()
		var result protocol.ClaimResponse
		post(p, protocol.ClaimPath, protocol.ClaimRequest{Version: protocol.Version, BootID: p.boot, Slots: 1}, &result)
		return result.Work
	}
	submitFailure := func(p path, work protocol.Assignment, code, stage string) {
		t.Helper()
		var result protocol.ResultsResponse
		post(p, protocol.ResultsPath, protocol.ResultsRequest{Version: protocol.Version, BootID: p.boot, Results: []protocol.Submission{{
			Lease: work.Work.LeaseToken, AllowanceID: work.AllowanceID, Requests: 1, LatencyMillis: 15, FailureStage: stage,
			Result: provider.Result{State: "failed", Code: code, EgressRegion: strings.ToLower(p.region)},
		}}}, &result)
		if len(result.Receipts) != 1 || result.Receipts[0].Status != "accepted" {
			t.Fatalf("settlement returned %+v", result)
		}
	}
	owner, steam := uuid.NewV7(), uuid.NewV7()
	_, err = pool.Exec(ctx, `INSERT INTO harvest_v2.product_sources (id,product_key,provider,endpoint,credential_ref,enabled)
		VALUES ($1,'route-fixture','web','http://127.0.0.1/web','fixture',true),
			($2,'route-fixture','steam','http://127.0.0.1/steam','fixture',true)`, owner, steam)
	must(err)
	web := func(name string) collection.CollectionRequest {
		t.Helper()
		request, err := a.collection.RequestCollection(ctx, owner, "web", collection.RequestSpec{Execution: "prefill", SourceKeys: []string{"https://" + name}, Refresh: true})
		must(err)
		return request
	}
	enable(cn)
	appid, err := a.collection.RequestCollection(ctx, steam, "steam", collection.RequestSpec{Execution: "prefill", SourceKeys: []string{"550"}})
	must(err)
	for _, item := range appid.Items {
		if item.Scope.EgressSet != "INTL" || item.Reason != "no_eligible_egress" {
			t.Fatalf("CN-only Steam prefill: %+v", item)
		}
	}
	if work := claim(cn); len(work) != 0 {
		t.Fatal("CN acquired Steam prefill")
	}
	// One unknown Web origin can start on CN. Its transport failure remains on
	// the same Work, and the other Worker takes over with a different grant.
	retry := web("exhausted.example.org")
	first := claim(cn)
	if len(first) != 1 || first[0].Work.RunID != retry.Items[0].RunID {
		t.Fatalf("first route: %+v", first)
	}
	grant := first[0]
	if !grant.RequestUntil.Before(grant.ValidUntil) || grant.ValidUntil.Sub(grant.ValidFrom) < 120*time.Second {
		t.Fatalf("quota cutoff constrained a valid 120-second policy: %+v", grant)
	}
	q := queries.New(pool)
	// Evaluate the next fixed window before the old grant settles. Its quota
	// belongs to the previous window but its execution slot still counts.
	usage, err := q.NetworkGroupUsage(ctx, queries.NetworkGroupUsageParams{EgressGroup: cn.group,
		Class: provider.WebHTTP, WindowStart: grant.RequestUntil, AsOf: grant.RequestUntil})
	must(err)
	if usage.Booked != 0 || usage.Active != 1 {
		t.Fatalf("next-window quota or live concurrency miscounted: %+v", usage)
	}
	enable(us)
	for range appid.Items {
		work := claim(us)
		if len(work) != 1 || work[0].Work.Provider != "steam" || work[0].Work.Scope.EgressSet != "INTL" {
			t.Fatalf("international node did not receive Steam work: %+v", work)
		}
		submitFailure(us, work[0], "source_missing", "")
	}
	submitFailure(cn, first[0], "timeout", "connection")
	retry, err = a.collection.GetCollectionRequest(ctx, owner, "web", retry.ID)
	must(err)
	if retry.Items[0].FailureStage != "connection" || !retry.Items[0].Redispatched || retry.Items[0].State != "pending" {
		t.Fatalf("first route diagnostic: %+v", retry)
	}
	_, err = pool.Exec(ctx, "UPDATE harvest_v2.run_items SET available_at=clock_timestamp() WHERE id=$1", first[0].Work.ID)
	must(err)
	if work := claim(cn); len(work) != 0 {
		t.Fatalf("failed CN group preempted an available alternative: %+v", work)
	}
	second := claim(us)
	if len(second) != 1 || second[0].Work.ID != first[0].Work.ID || second[0].AllowanceID == first[0].AllowanceID || second[0].Work.LeaseGeneration != 2 {
		t.Fatalf("expected same Work reassigned to US: %+v", second)
	}
	submitFailure(us, second[0], "timeout", "response_headers")
	// A delayed replay of the original receipt stays idempotent after takeover.
	submitFailure(cn, first[0], "timeout", "connection")
	retry, err = a.collection.GetCollectionRequest(ctx, owner, "web", retry.ID)
	must(err)
	if retry.State != "failed" || retry.Items[0].ActualRegion != "US" || retry.Items[0].Worker != us.worker {
		t.Fatalf("attempt limit or provenance: %+v", retry)
	}
	var grants, used int
	must(pool.QueryRow(ctx, "SELECT count(*),sum(used) FROM harvest_v2.network_grants WHERE work_id=$1", first[0].Work.ID).Scan(&grants, &used))
	if grants != 2 || used != 2 {
		t.Fatalf("grants=%d used=%d", grants, used)
	}

	submitPage := func(p path, assignment protocol.Assignment) {
		t.Helper()
		work := assignment.Work
		result, err := provider.Collect(ctx, provider.Request{Provider: work.Provider, Kind: work.Kind,
			Key: work.CanonicalSourceKey, Scope: provider.Conditions(work.Scope)}, routingHTTPFixture{})
		must(err)
		if result.State != "succeeded" {
			t.Fatalf("fixture page result: %+v", result)
		}
		result.EgressRegion = strings.ToLower(p.region)
		var accepted protocol.ResultsResponse
		post(p, protocol.ResultsPath, protocol.ResultsRequest{Version: protocol.Version, BootID: p.boot, Results: []protocol.Submission{{
			Lease: work.LeaseToken, AllowanceID: assignment.AllowanceID, Requests: 1, LatencyMillis: 180,
			Result: result,
		}}}, &accepted)
		if len(accepted.Receipts) != 1 || accepted.Receipts[0].Status != "accepted" {
			t.Fatalf("fixture page result not accepted: %+v", accepted)
		}
	}
	intlOnly := web("intl-only.example.org")
	domestic := claim(cn)
	if len(domestic) != 1 {
		t.Fatalf("unknown page Work not claimed: %+v", domestic)
	}
	submitFailure(cn, domestic[0], "timeout", "connection")
	_, err = pool.Exec(ctx, "UPDATE harvest_v2.run_items SET available_at=clock_timestamp() WHERE id=$1", domestic[0].Work.ID)
	must(err)
	international := claim(us)
	if len(international) != 1 || international[0].Work.ID != domestic[0].Work.ID {
		t.Fatalf("international recovery Work: %+v", international)
	}
	submitPage(us, international[0])
	intlOnly, err = a.collection.GetCollectionRequest(ctx, owner, "web", intlOnly.ID)
	must(err)
	if intlOnly.State != "completed" || intlOnly.Items[0].ActualRegion != "US" || !intlOnly.Items[0].Redispatched {
		t.Fatalf("international recovery lost provenance: %+v", intlOnly)
	}
	intlAgain := web("intl-only.example.org")
	if work := claim(cn); len(work) != 0 {
		t.Fatalf("CN preempted learned international route: %+v", work)
	}
	current := claim(us)
	if len(current) != 1 || current[0].Work.RunID != intlAgain.Items[0].RunID {
		t.Fatalf("preferred international route: %+v", current)
	}
	submitPage(us, current[0])

	// Learn that CN reached another source from a normal 404, then verify a
	// new request prefers CN even though the US Worker asks first.
	learn := web("cn-only.example.org")
	known := claim(cn)
	if len(known) != 1 || known[0].Work.RunID != learn.Items[0].RunID {
		t.Fatalf("learning Work: %+v", known)
	}
	submitFailure(cn, known[0], "source_missing", "")
	// A successful route from the prior weekly run still gets preference.
	mustExec := func(statement string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, statement, args...)
		must(err)
	}
	const preferenceSource = "https://cn-only.example.org"
	mustExec(`UPDATE harvest_v2.source_routes SET last_success_at=statement_timestamp()-interval '7 days 2 hours',
		latency_millis=350 WHERE source_key=$1 AND egress_group=$2`, preferenceSource, cn.group)
	var rank int
	var latency int64
	var youngFallback, agedFallback bool
	must(pool.QueryRow(ctx, `SELECT
		harvest_v2.source_route_rank('web',$1,'web.http','{}',$2),
		harvest_v2.source_route_latency('web',$1,'web.http','{}',$2),
		harvest_v2.route_allows_work('web',$1,'web.http','{}',$3,'web_http',statement_timestamp()-interval '20 seconds',4),
		harvest_v2.route_allows_work('web',$1,'web.http','{}',$3,'web_http',statement_timestamp()-interval '31 seconds',4)`,
		preferenceSource, cn.group, us.group).Scan(&rank, &latency, &youngFallback, &agedFallback))
	if rank != 0 || latency != 3 || youngFallback || !agedFallback {
		t.Fatalf("weekly routing preference: rank=%d latency=%d fallback=%t/%t", rank, latency, youngFallback, agedFallback)
	}
	again := web("cn-only.example.org")
	pl := claim(us)
	if len(pl) != 0 {
		t.Fatalf("US bypassed recently successful CN path: %+v", pl)
	}
	next := claim(cn)
	if len(next) != 1 || next[0].Work.RunID != again.Items[0].RunID {
		t.Fatalf("known source did not prefer CN: %+v", next)
	}
	var busyFallback bool
	must(pool.QueryRow(ctx, `SELECT harvest_v2.route_allows_work('web',$1,'web.http','{}',$2,'web_http',statement_timestamp(),4)`,
		preferenceSource, us.group).Scan(&busyFallback))
	if !busyFallback {
		t.Fatal("preferred route with no free slot blocked a healthy alternative")
	}
	submitFailure(cn, next[0], "source_missing", "")

	mustExec(`UPDATE harvest_v2.source_routes SET last_success_at=statement_timestamp()-interval '8 days 1 second'
		WHERE source_key=$1 AND egress_group=$2`, preferenceSource, cn.group)
	must(pool.QueryRow(ctx, `SELECT harvest_v2.source_route_rank('web',$1,'web.http','{}',$2),
		harvest_v2.source_route_latency('web',$1,'web.http','{}',$2)`, preferenceSource, cn.group).Scan(&rank, &latency))
	if rank != 1 || latency != 0 {
		t.Fatalf("expired routing preference was retained: rank=%d latency=%d", rank, latency)
	}

	plan, err := a.collection.SavePlan(ctx, uuid.Nil(), 0, collection.PlanSpec{Provider: "web", Kind: "web.http",
		Scopes:   []collection.Scope{{EgressRegion: "CN"}},
		Schedule: collection.ScheduleSpec{Type: collection.FixedInterval, TimeZone: "UTC", Anchor: time.Now().UTC().Truncate(time.Second), IntervalSeconds: 3600}})
	must(err)
	_, err = pool.Exec(ctx, "INSERT INTO harvest_v2.source_members VALUES ($1,'https://fixed.example.org')", owner)
	must(err)
	fixed, err := a.collection.RequestCollection(ctx, owner, "web", collection.RequestSpec{Execution: "manual", SourceKeys: []string{"https://fixed.example.org"}, Kinds: []string{"web.http"}})
	must(err)
	if other := claim(us); len(other) != 0 {
		t.Fatalf("US claimed fixed CN observation: %+v", other)
	}
	exact := claim(cn)
	if len(exact) != 1 {
		t.Fatal("fixed CN Work was unavailable on CN")
	}
	submitFailure(cn, exact[0], "timeout", "connection")
	fixed, err = a.collection.GetCollectionRequest(ctx, owner, "web", fixed.ID)
	must(err)
	if fixed.State != "pending" || fixed.Items[0].ActualRegion != "CN" || !fixed.Items[0].Redispatched {
		t.Fatalf("fixed observation did not retain a retry in CN: %+v", fixed)
	}
	mustExec("UPDATE harvest_v2.run_items SET available_at=clock_timestamp() WHERE id=$1", exact[0].Work.ID)
	if outside := claim(us); len(outside) != 0 {
		t.Fatalf("US claimed a retry for fixed CN observation: %+v", outside)
	}
	retried := claim(cn)
	if len(retried) != 1 || retried[0].Work.ID != exact[0].Work.ID || retried[0].Work.LeaseGeneration != 2 {
		t.Fatalf("expected in-region retry of the same Work: %+v", retried)
	}
	submitFailure(cn, retried[0], "timeout", "connection")
	fixed, err = a.collection.GetCollectionRequest(ctx, owner, "web", fixed.ID)
	must(err)
	if fixed.State != "failed" || fixed.Items[0].ActualRegion != "CN" || len(claim(cn)) != 0 {
		t.Fatalf("fixed observation did not exhaust its attempt limit in CN: %+v", fixed)
	}

	plan.Scopes = []collection.Scope{{EgressSet: "INTL"}}
	plan, err = a.collection.SavePlan(ctx, plan.ID, plan.Revision, plan.PlanSpec)
	must(err)
	enable(hk)
	regional, err := a.collection.RequestCollection(ctx, owner, "web", collection.RequestSpec{
		Execution: "manual", SourceKeys: []string{"https://fixed.example.org"}, Kinds: []string{"web.http"}, Refresh: true,
	})
	must(err)
	firstInSet := claim(us)
	if len(firstInSet) != 1 || firstInSet[0].Work.RunID != regional.Items[0].RunID {
		t.Fatalf("expected first Work in the INTL set: %+v", firstInSet)
	}
	submitFailure(us, firstInSet[0], "timeout", "connection")
	mustExec("UPDATE harvest_v2.run_items SET available_at=clock_timestamp() WHERE id=$1", firstInSet[0].Work.ID)
	if outside := claim(cn); len(outside) != 0 {
		t.Fatalf("CN claimed a retry for fixed INTL set: %+v", outside)
	}
	if failed := claim(us); len(failed) != 0 {
		t.Fatalf("failed US route preempted HK in the same set: %+v", failed)
	}
	retryInSet := claim(hk)
	if len(retryInSet) != 1 || retryInSet[0].Work.ID != firstInSet[0].Work.ID || retryInSet[0].Work.LeaseGeneration != 2 {
		t.Fatalf("expected HK to take over the same Work in INTL: %+v", retryInSet)
	}
	submitPage(hk, retryInSet[0])
	regional, err = a.collection.GetCollectionRequest(ctx, owner, "web", regional.ID)
	must(err)
	if regional.State != "completed" || regional.Items[0].ActualRegion != "HK" || regional.Items[0].ActualSet != "INTL" {
		t.Fatalf("fixed set retry has incorrect provenance: %+v", regional)
	}
	// The dual-region check below starts with a clean source route and verifies
	// that the prior successful HK response cannot stand in for either region.
	mustExec("DELETE FROM harvest_v2.source_routes WHERE source_key='https://fixed.example.org'")

	// A full Run can request both regions and Auto. With a healthy response in
	// each fixed region, Auto does not send a third request for the page.
	plan.Enabled = true
	plan.Scopes = []collection.Scope{{EgressRegion: "CN"}, {EgressRegion: "US"}, {}}
	plan, err = a.collection.SavePlan(ctx, plan.ID, plan.Revision, plan.PlanSpec)
	must(err)
	full, err := a.collection.RunNow(ctx, plan.ID)
	must(err)
	must(a.collection.Tick(ctx))
	for _, expected := range []path{cn, us} {
		work := claim(expected)
		if len(work) != 1 || work[0].Work.Scope.EgressRegion != expected.region {
			t.Fatalf("fixed observation missing for %s: %+v", expected.region, work)
		}
		submitPage(expected, work[0])
	}
	if extra := claim(us); len(extra) != 0 {
		t.Fatalf("Auto did not reuse compatible HTTP evidence: %+v", extra)
	}
	must(a.collection.Tick(ctx))
	full, err = a.collection.GetRun(ctx, full.ID)
	must(err)
	if full.CompletedCount != 3 {
		t.Fatalf("multi-region Auto reuse did not finish all Work: %+v", full)
	}
	var observedRegions string
	must(pool.QueryRow(ctx, `SELECT string_agg(DISTINCT egress_region,',' ORDER BY egress_region)
		FROM harvest_v2.current_results WHERE provider='web' AND source_key='https://fixed.example.org' AND section='http'`).Scan(&observedRegions))
	if observedRegions != "CN,HK,US" {
		t.Fatalf("fixed observations lost actual regional evidence: %s", observedRegions)
	}

	// Exercise one full Storefront rotation with a live prefill queue. The
	// matching original, not the shared alias, must receive the reservation.
	mustExec("UPDATE harvest_v2.network_policies SET enabled=false WHERE egress_group=$1 AND class='steam_storefront'", hk.group)
	mustExec(`UPDATE harvest_v2.network_policies SET dispatch_turn=0,requests=30,burst=2
		WHERE egress_group=$1 AND class='steam_storefront'`, us.group)
	mustExec("INSERT INTO harvest_v2.source_members(product_source_id,canonical_source_key) VALUES ($1,'620')", steam)
	initial, err := a.collection.RequestCollection(ctx, steam, "steam", collection.RequestSpec{
		Execution: "initial", SourceVersions: map[string]int64{"620": 1}, SourceKeys: []string{"620"}, Kinds: []string{"steam.events", "steam.details"}, History: true,
	})
	must(err)
	initial, err = a.collection.GetCollectionRequest(ctx, steam, "steam", initial.InitialRequests["620"])
	must(err)
	prefill, err := a.collection.RequestCollection(ctx, steam, "steam", collection.RequestSpec{
		Execution: "prefill", SourceKeys: []string{"620", "621", "622", "623", "624", "625"},
	})
	must(err)
	for turn := range 8 {
		work := claim(us)
		if len(work) != 1 {
			t.Fatalf("turn %d: missing Storefront assignment", turn)
		}
		got := work[0].Work
		if turn == 0 && (got.CanonicalSourceKey != "620" || got.RunID != initial.Items[0].RunID) {
			t.Fatal("prefill failed to promote the shared original")
		}
		if (got.Kind == "steam.events") != (turn == 7) {
			t.Fatalf("unexpected dispatch on turn %d: %s", turn, got.Kind)
		}
		if turn == 7 {
			queued, err := a.collection.GetCollectionRequest(ctx, steam, "steam", prefill.ID)
			must(err)
			if queued.Items[len(queued.Items)-1].Reason != "waiting_backfill" {
				t.Fatal("missing background grant diagnostic")
			}
		}
		submitFailure(us, work[0], "source_missing", "")
	}
	// A two-call history page cannot consume a one-call remainder. A failed
	// poll while cooling must leave the reserved turn intact.
	mustExec(`UPDATE harvest_v2.network_policies SET dispatch_turn=15,requests=1,burst=1,window_seconds=1,
		cooldown_until=now()+interval '5 minutes' WHERE egress_group=$1 AND class='steam_storefront'`, us.group)
	if len(claim(us)) != 0 {
		t.Fatal("claimed during cooldown")
	}
	mustExec(`UPDATE harvest_v2.network_policies SET cooldown_until=NULL WHERE egress_group=$1 AND class='steam_storefront'`, us.group)
	mustExec(`UPDATE harvest_v2.network_grants SET reserved_at=reserved_at-interval '2 minutes'
		WHERE egress_group=$1 AND class='steam_storefront' AND settled_at IS NOT NULL`, us.group)
	work := claim(us)
	if len(work) != 1 || work[0].Work.Kind != "steam.details" {
		t.Fatal("an unaffordable history page blocked one-call work")
	}
	submitFailure(us, work[0], "source_missing", "")
	var turn int64
	must(pool.QueryRow(ctx, "SELECT dispatch_turn FROM harvest_v2.network_policies WHERE egress_group=$1 AND class='steam_storefront'", us.group).Scan(&turn))
	if turn != 16 {
		t.Fatalf("empty poll consumed a turn: %d", turn)
	}
}

type routingHTTPFixture struct{}

func (routingHTTPFixture) Do(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Proto: "HTTP/1.1", Request: r,
		Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body:   io.NopCloser(strings.NewReader("<!doctype html><html lang=en><title>Routing fixture</title><body>Page</body></html>"))}, nil
}
