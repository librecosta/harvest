package center

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/provider"
	"github.com/librecosta/harvest/internal/registry"
	"github.com/librecosta/harvest/internal/results"
)

var nativeConfig = flag.String("v2-config", "", "explicit disposable Harvest V2 Center configuration")

func TestNativeV2Center(t *testing.T) {
	if *nativeConfig == "" {
		t.Skip("requires an explicitly migrated disposable PostgreSQL 18 database")
	}
	cfg, err := config.LoadV2Center(*nativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") ||
		!strings.HasPrefix(cfg.HTTP.Listen, "127.0.0.1:") {
		t.Fatal("native test requires a dedicated loopback *_native_test database and HTTP listener")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	const productTokenCN = "v2-local-test-cn-credential-0123456789"
	const productTokenINTL = "v2-local-test-intl-credential-0123456789"
	const sourceToken = "v2-local-test-source-credential-0123456789"
	key := fmt.Sprintf("fixture-%x", time.Now().UnixNano())
	cfg.Auth.Products = []config.V2Credential{{Name: key + "-first", Token: productTokenCN}, {Name: key + "-second", Token: productTokenINTL}}

	ops := cfg.Auth.Operators[0].Token

	var cnInventory atomic.Value
	cnInventory.Store(`{"app_ids":["434000","1332010","1332010"]}`)
	var intlInventory atomic.Value
	intlInventory.Store(`{"app_ids":["1332010","1145360"]}`)
	var intlReads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sourceToken {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/cn":
			_, _ = io.WriteString(w, cnInventory.Load().(string))
		case "/intl":
			intlReads.Add(1)
			_, _ = io.WriteString(w, intlInventory.Load().(string))
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	cfg.Auth.SourceKeys = []config.V2Credential{{Name: "test-snapshot", Token: sourceToken, Origin: upstream.URL}}
	appCtx, stop := context.WithCancel(ctx)
	exit := make(chan error, 1)
	go func() { exit <- Run(appCtx, cfg, slog.New(slog.DiscardHandler)) }()
	defer func() {
		stop()
		select {
		case err := <-exit:
			if err != nil {
				t.Errorf("Center exit: %v", err)
			}
		case <-time.After(12 * time.Second):
			t.Error("Center did not shut down")
		}
	}()

	client := &http.Client{Timeout: 3 * time.Second}
	base := "http://" + cfg.HTTP.Listen
	for {
		probe, err := client.Get(base + "/readyz")
		if err == nil {
			probe.Body.Close()
			if probe.StatusCode == 204 {
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("Center did not become ready")
		case <-time.After(25 * time.Millisecond):
		}
	}

	request := func(method, path, token string, in, out any, expected int) {
		t.Helper()
		var body []byte
		if in != nil {
			body, err = json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != expected {
			diagnostic, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, expected, diagnostic)
		}
		if out != nil {
			if err := json.UnmarshalRead(resp.Body, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	const management = "/internal/v2/management"
	const snapshots = "/internal/v2/results/steam/snapshot"
	const increment = "/internal/v2/results/steam"
	request("GET", management+"/plans", productTokenCN, nil, nil, 401)
	var retention, updated results.Retention
	request("GET", management+"/result-retention", ops, nil, &retention, 200)
	request("PUT", management+"/result-retention", ops, results.Retention{Revision: retention.Revision, BufferDays: 7, RunDays: retention.RunDays, WorkDays: retention.WorkDays, OrphanDays: retention.OrphanDays}, &updated, 200)
	if updated.Revision != retention.Revision+1 || updated.BufferDays != 7 {
		t.Fatalf("result retention update: %+v", updated)
	}
	request("PUT", management+"/result-retention", ops, retention, nil, 409)
	var cn, intl registry.Source
	for _, source := range []struct {
		region string
		output *registry.Source
	}{{"cn", &cn}, {"intl", &intl}} {
		request("POST", management+"/product-sources", ops, registry.Registration{
			ProductKey: map[string]string{"cn": key + "-first", "intl": key + "-second"}[source.region], Provider: "steam", Enabled: true,
			Endpoint: upstream.URL + "/" + source.region, CredentialRef: "test-snapshot",
		}, source.output, 201)
	}
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	var coverage []sourceCoverage
	request("GET", management+"/product-sources/coverage", ops, nil, &coverage, 200)
	if !slices.ContainsFunc(coverage, func(row sourceCoverage) bool {
		return row.Provider == "steam" && row.ActiveRegistrations >= 2 && row.MemberCount > row.DistinctSourceCount
	}) {
		t.Fatalf("inventory coverage omitted duplicated membership: %+v", coverage)
	}

	var plan collection.Plan
	anchor := time.Now().UTC().Truncate(time.Minute).Add(-time.Hour)
	request("POST", management+"/plans", ops, collection.PlanSpec{
		Provider: "steam", Kind: "steam.details", Enabled: true,
		Schedule: collection.ScheduleSpec{Type: collection.FixedInterval, TimeZone: "UTC", Anchor: anchor, IntervalSeconds: 3600},
		Scopes:   []collection.Scope{{Language: "english", Market: "US"}},
	}, &plan, 201)
	runURL := management + "/plans/" + plan.ID.String() + "/run"
	var first, repeated collection.Run
	request("POST", runURL, ops, nil, &first, 202)
	request("POST", runURL, ops, nil, &repeated, 202)
	if first.ID != repeated.ID {
		t.Fatal("manual requests did not reuse the active Run")
	}
	for first.State == "preparing" {
		request("GET", management+"/runs/"+first.ID.String(), ops, nil, &first, 200)
		if ctx.Err() != nil {
			t.Fatal("Run preparation timed out")
		}
		time.Sleep(30 * time.Millisecond)
	}
	if first.State != "running" || first.SourceCount != 3 || first.WorkCount != 3 {
		t.Fatalf("unexpected deduplicated Run: %+v", first)
	}

	write := func(effects ...results.Effect) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := results.Record(ctx, tx, "steam", effects); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	details := func(id string) results.Effect {
		return results.Effect{SourceKey: id, Section: "details", ConditionKey: "english/US", EgressRegion: "cn",
			ObservedAt: now, Data: jsontext.Value(`{"title":"Fixture"}`)}
	}
	write(details("434000"), details("1332010"), details("1145360"))
	var page, other, next results.Page
	request("GET", snapshots+"?limit=1", productTokenCN, nil, &page, 200)
	if len(page.Entries) != 1 || page.NextPage == "" {
		t.Fatalf("first snapshot page: %+v", page)
	}
	request("GET", snapshots+"?limit=1&page="+page.NextPage, productTokenCN, nil, &next, 200)
	if len(next.Entries) != 1 || next.NextPage != "" || next.Position != page.Position ||
		page.Entries[0].SourceKey == next.Entries[0].SourceKey {
		t.Fatalf("unexpected paged snapshot: %+v / %+v", page, next)
	}
	request("GET", snapshots, productTokenINTL, nil, &other, 200)
	if len(other.Entries) != 2 || other.Entries[0].SourceKey != "1145360" {
		t.Fatalf("INTL membership filter: %+v", other)
	}
	price := details("434000")
	price.Section, price.Data, price.Confirm = "price", jsontext.Value(`{"cents":0}`), true
	write(price)
	price.ObservedAt = now.Add(time.Second)
	write(price)
	deltaURL := increment + "?after=" + page.Cursor
	var delta results.Page
	request("GET", deltaURL, productTokenCN, nil, &delta, 200)
	if len(delta.Entries) != 2 || delta.Entries[0].Operation != "updated" ||
		delta.Entries[1].Operation != "confirmed" || len(delta.Entries[1].Data) != 0 ||
		delta.Entries[0].ContentHash != delta.Entries[1].ContentHash {
		t.Fatalf("expected a changed price and a lightweight confirmation: %+v", delta)
	}
	params := url.Values{
		"source_key": {price.SourceKey}, "section": {"price"},
		"condition_key": {price.ConditionKey}, "content_hash": {delta.Entries[1].ContentHash},
	}
	var recovered results.Content
	request("GET", increment+"/content?"+params.Encode(), productTokenCN, nil, &recovered, 200)
	if recovered.ContentHash != delta.Entries[1].ContentHash || !bytes.Contains(recovered.Data, []byte("cents")) {
		t.Fatalf("unable to recover a bodyless confirmation: %+v", recovered)
	}
	request("GET", increment+"/content?"+params.Encode(), productTokenINTL, nil, nil, 404)
	params.Set("section", "details")
	request("GET", increment+"/content?"+params.Encode(), productTokenCN, nil, nil, 404)

	cnInventory.Store(`{"app_ids":["1145360","bad-id"]}`)
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	request("GET", deltaURL, productTokenCN, nil, &delta, 200)
	cnInventory.Store(`{"app_ids":["1145360","1332010","434000"]}`)
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	var additions, full results.Page
	request("GET", snapshots+"?additions=1&resume="+page.Cursor, productTokenCN, nil, &additions, 200)
	request("GET", snapshots+"?resume="+page.Cursor, productTokenCN, nil, &full, 200)
	if additions.AdditionsSince != page.MemberVersion || len(additions.Entries) != 1 || additions.Entries[0].SourceKey != "1145360" ||
		len(full.Entries) != 4 || full.ResumeCursor != additions.ResumeCursor {
		t.Fatalf("wrong Steam addition coverage: %+v / %+v", additions, full)
	}
	cnInventory.Store(`{"app_ids":["1145360"]}`)
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	var reset struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	request("GET", deltaURL, productTokenCN, nil, &reset, 410)
	if reset.Error != "snapshot_required" || reset.Reason != "membership_changed" {
		t.Fatalf("unexpected membership reset: %+v", reset)
	}
	var joined results.Page
	request("GET", snapshots, productTokenCN, nil, &joined, 200)
	if len(joined.Entries) != 1 || joined.Entries[0].SourceKey != "1145360" {
		t.Fatalf("new member did not immediately see pre-existing current result: %+v", joined)
	}
	// A changed registration must not authorize a removed key, even if its
	// deltas are retained. A new snapshot can still resume the previous position.
	changed := details("1145360")
	changed.Data = jsontext.Value(`{"title":"new"}`)
	changed.ObservedAt = now.Add(2 * time.Second)
	write(changed)
	var resumed, history results.Page
	request("GET", snapshots+"?additions=1&resume="+page.Cursor, productTokenCN, nil, &resumed, 200)
	if resumed.AdditionsSince != 0 || len(resumed.Entries) != 1 || resumed.ResumePosition != page.Position || resumed.ResumeCursor == "" || resumed.Position <= resumed.ResumePosition {
		t.Fatal("missing coverage boundary")
	}
	request("GET", increment+"?after="+resumed.ResumeCursor, productTokenCN, nil, &history, 200)
	if len(history.Entries) != 1 || history.Entries[0].SourceKey != "1145360" || history.Position != resumed.Position {
		t.Fatal("wrong visible interval")
	}
	request("GET", snapshots+"?resume="+other.Cursor, productTokenCN, nil, nil, 410)
	request("GET", snapshots+"?resume=bad", productTokenCN, nil, nil, 400)
	request("GET", snapshots+"?page="+page.NextPage+"&resume="+page.Cursor, productTokenCN, nil, nil, 410)
	cnInventory.Store(`{"app_ids":[]}`)
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	var empty results.Page
	request("GET", snapshots, productTokenCN, nil, &empty, 200)
	if len(empty.Entries) != 0 {
		t.Fatalf("authoritative empty inventory retained old members: %+v", empty)
	}
	pruned, err := results.New(pool).Prune(ctx, "steam", now.Add(time.Minute))
	if err != nil || pruned < 5 {
		t.Fatalf("expected at least 5 pruned results, got %d: %v", pruned, err)
	}
	_, err = results.New(pool).Incremental(ctx, intl.ID, "steam", other.Cursor, 10)
	if !errors.Is(err, results.ErrSnapshotRequired) {
		t.Fatalf("expired cursor returned %v", err)
	}
	request("POST", management+"/product-sources/"+cn.ID.String()+"/revoke", ops,
		map[string]int64{"revision": cn.Revision}, nil, 200)
	request("GET", snapshots, productTokenCN, nil, nil, 403)
	request("GET", snapshots+"?resume="+page.Cursor, productTokenCN, nil, nil, 403)
	var truncated results.Page
	request("GET", snapshots+"?resume="+other.Cursor, productTokenINTL, nil, &truncated, 200)
	if truncated.ResumePosition != truncated.RetainedThrough || truncated.RetainedThrough <= other.Position {
		t.Fatal("did not expose the lost prefix")
	}
	request("GET", snapshots, productTokenINTL, nil, &other, 200)
	if len(other.Entries) != 2 {
		t.Fatalf("CN revoke or buffer pruning affected INTL current data: %+v", other)
	}
	request("POST", management+"/product-sources/"+intl.ID.String()+"/revoke", ops,
		map[string]int64{"revision": intl.Revision}, nil, 200)
	var replacement registry.Source
	request("POST", management+"/product-sources", ops, registry.Registration{
		ProductKey: key + "-second", Provider: "steam", Enabled: true,
		Endpoint: upstream.URL + "/intl", CredentialRef: "test-snapshot",
	}, &replacement, 201)
	request("POST", management+"/product-sources/sync/steam", ops, nil, nil, 204)
	var replacementPage results.Page
	request("GET", snapshots, productTokenINTL, nil, &replacementPage, 200)
	if replacement.ID == intl.ID || replacementPage.MemberVersion != other.MemberVersion {
		t.Fatal("test needs a replacement registration with the same membership version")
	}
	request("GET", increment+"?after="+other.Cursor, productTokenINTL, nil, nil, 410)

	scheduler := collection.New(pool, nil)
	const worker = "fixture-worker"
	detailWork, err := scheduler.Claim(ctx, worker, []string{"CN"}, 16, 30*time.Second)
	if err != nil || len(detailWork) != 0 {
		t.Fatalf("revoked source still supplied work to the frozen Run: %d, %v", len(detailWork), err)
	}
	var playersPlan collection.Plan
	request("POST", management+"/plans", ops, collection.PlanSpec{
		Provider: "steam", Kind: "steam.players", Enabled: true,
		Schedule: collection.ScheduleSpec{
			Type: collection.FixedInterval, TimeZone: "UTC",
			Anchor: time.Now().UTC().Truncate(time.Hour).Add(-time.Hour), IntervalSeconds: 3600,
		},
		Scopes: []collection.Scope{{}},
	}, &playersPlan, 201)
	var playersRun collection.Run
	request("POST", management+"/plans/"+playersPlan.ID.String()+"/run", ops, nil, &playersRun, 202)
	for playersRun.State == "preparing" {
		request("GET", management+"/runs/"+playersRun.ID.String(), ops, nil, &playersRun, 200)
		time.Sleep(30 * time.Millisecond)
	}
	work, err := scheduler.Claim(ctx, worker, []string{"CN"}, 1, 30*time.Second)
	if err != nil || len(work) != 1 || work[0].RunID != playersRun.ID {
		t.Fatalf("claim Players: %+v, %v", work, err)
	}
	item := work[0]
	collected, err := provider.Collect(ctx, provider.Request{
		Provider: item.Provider, Kind: item.Kind, Key: item.CanonicalSourceKey, Scope: provider.Conditions(item.Scope),
	}, playersFixture{})
	if err != nil {
		t.Fatal(err)
	}
	collected.EgressRegion = "cn"
	token := item.LeaseToken
	firstReceipt, err := scheduler.Submit(ctx, worker, "CN", token, collected)
	if err != nil || firstReceipt.WorkState != "completed" {
		t.Fatalf("accept Players: %+v, %v", firstReceipt, err)
	}
	replayReceipt, err := scheduler.Submit(ctx, worker, "CN", token, collected)
	if err != nil || replayReceipt != firstReceipt {
		t.Fatalf("replay Players: %+v, %v", replayReceipt, err)
	}
	token.LeaseGeneration++
	if _, err := scheduler.Submit(ctx, worker, "CN", token, collected); !errors.Is(err, collection.ErrLeaseConflict) {
		t.Fatalf("wrong generation accepted: %v", err)
	}
	var samples results.Page
	request("GET", increment+"?after="+replacementPage.Cursor, productTokenINTL, nil, &samples, 200)
	if len(samples.Entries) != 1 || samples.Entries[0].Operation != "sample" {
		t.Fatalf("Players sample or replay count is incorrect: %+v", samples)
	}
	var observed struct {
		PlayerCount *int64 `json:"player_count"`
	}
	if err := json.Unmarshal(samples.Entries[0].Data, &observed); err != nil ||
		observed.PlayerCount == nil || *observed.PlayerCount != 0 {
		t.Fatalf("Players sample did not preserve zero: %+v, %v", samples.Entries[0], err)
	}

	const product = "/internal/v2/product/steam"
	// Reusing this hour's sample must retain the original publication fence.
	var reused collection.CollectionRequest
	request("POST", product+"/collection-requests", productTokenINTL, collection.RequestSpec{
		Execution: "manual", SourceKeys: []string{item.CanonicalSourceKey}, Kinds: []string{"steam.players"}, Refresh: true,
	}, &reused, 202)
	var shared []collection.SteamProgressItem
	request("GET", product+"/collection-progress?sources="+item.CanonicalSourceKey, productTokenINTL, nil, &shared, 200)
	if len(shared) != 1 || shared[0].RequestID != reused.ID || shared[0].State != "completed" || shared[0].ResultPosition != samples.Entries[0].Position {
		t.Fatalf("shared sample lost its result position: %+v", shared)
	}
	keys := []string{"4010000001", "4010000002", "4010000003"}
	collect := func(key string) {
		t.Helper()
		var result collection.CollectionRequest
		request("POST", product+"/collection-requests", productTokenINTL, collection.RequestSpec{
			Execution: "manual", SourceKeys: []string{key}, Kinds: []string{"steam.players"},
		}, &result, 202)
		if len(result.Items) != 1 || result.Items[0].SourceKey != key {
			t.Fatalf("expected one collection item for %s, got %+v", key, result)
		}
	}
	reads := intlReads.Load()
	for _, key := range []string{"4010000011", "4010000012", "4010000013"} {
		intlInventory.Store(`{"app_ids":["1332010","1145360","4010000011","4010000012","4010000013"]}`)
		request("POST", product+"/sync", productTokenINTL, nil, nil, 204)
		collect(key)
	}
	before := intlReads.Load() - reads
	reads = intlReads.Load()
	intlInventory.Store(`{"app_ids":["1332010","1145360","4010000001","4010000002","4010000003"]}`)
	for _, key := range keys {
		collect(key)
	}
	after := intlReads.Load() - reads
	if before != 3 || after != 1 {
		t.Fatalf("inventory reads for three accepted requests: explicit=%d on demand=%d", before, after)
	}
	t.Logf("bulk intake: %d → %d inventory reads for three accepted collection requests", before, after)

	endpoint := product + "/collection-requests"
	request("POST", endpoint, productTokenINTL, map[string]any{"execution": "manual", "priority": "prefill",
		"source_keys": keys, "kinds": []string{"steam.price"}}, nil, 400)
	var initial collection.CollectionRequest
	request("POST", endpoint, productTokenINTL, collection.RequestSpec{
		Execution: "initial", SourceVersions: map[string]int64{keys[0]: 1}, SourceKeys: keys[:1], Kinds: []string{"steam.details", "steam.events"}, History: true,
	}, &initial, 202)
	// The first response is lost. A regrouped retry must only admit the new key.
	firstID := initial.InitialRequests[keys[0]]
	regroup := collection.RequestSpec{Execution: "initial", SourceKeys: keys[:2], SourceVersions: map[string]int64{keys[0]: 1, keys[1]: 1},
		Kinds: []string{"steam.events", "steam.details"}, History: true}
	var retry collection.CollectionRequest
	request("POST", endpoint, productTokenINTL, regroup, &retry, 202)
	secondID := retry.InitialRequests[keys[1]]
	if retry.State != "accepted" || retry.InitialRequests[keys[0]] != firstID || firstID == secondID {
		t.Fatalf("incorrect initial coverage: %+v", retry)
	}
	var second collection.CollectionRequest
	request("GET", endpoint+"/"+secondID.String(), productTokenINTL, nil, &second, 200)
	if len(second.Items) != 5 || slices.ContainsFunc(second.Items, func(w collection.RequestWork) bool { return w.SourceKey != keys[1] }) {
		t.Fatalf("previously accepted key was replayed: %+v", second)
	}
	request("GET", endpoint+"/"+initial.InitialRequests[keys[0]].String(), productTokenINTL, nil, &initial, 200)
	// One details scope and two languages each for the head and the full walk.
	if initial.Execution != "initial" || len(initial.Items) != 5 {
		t.Fatalf("unexpected initial collection: %+v", initial)
	}
	var progress []collection.SteamProgressItem
	request("GET", product+"/collection-progress?sources="+keys[0], productTokenINTL, nil, &progress, 200)
	if len(progress) != 4 || progress[1].History || !progress[2].History || progress[0].RequestID != firstID ||
		progress[0].Reason != "no_eligible_egress" || progress[3].Kind != "steam.players" {
		t.Fatalf("missing independent Steam progress: %+v", progress)
	}
	var activeSnapshot, active results.Page
	request("GET", snapshots, productTokenINTL, nil, &activeSnapshot, 200)
	request("GET", increment+"?after="+activeSnapshot.Cursor, productTokenINTL, nil, &active, 200)
	if !active.CollectionActive {
		t.Fatal("consumer cannot follow pending work independently of Admin")
	}
	for _, item := range initial.Items {
		run, err := scheduler.GetRun(ctx, item.RunID)
		if err != nil {
			t.Fatal(err)
		}
		intent, window := "initial", 2*time.Hour
		if item.Kind == "steam.events" && run.Execution == "backfill" {
			intent, window = "backfill", 24*time.Hour
		}
		if run.Execution != intent || run.WindowEnd.Sub(run.WindowStart) != window {
			t.Fatalf("wrong intent or deadline for %s: %+v", item.Kind, run)
		}
		var diagnostic struct {
			Priority string       `json:"priority_class"`
			Reasons  []workReason `json:"reasons"`
		}
		request("GET", management+"/runs/"+item.RunID.String()+"/diagnostics", ops, nil, &diagnostic, 200)
		if diagnostic.Priority != intent || len(diagnostic.Reasons) != 1 || diagnostic.Reasons[0].Reason != "no_eligible_egress" {
			t.Fatalf("unexpected queue diagnostics: %+v", diagnostic)
		}
	}
}

type playersFixture struct{}

func (playersFixture) Do(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.steampowered.com" || !strings.Contains(req.URL.Path, "/GetNumberOfCurrentPlayers/") {
		return nil, errors.New("unexpected Provider request")
	}
	return &http.Response{
		StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:    io.NopCloser(strings.NewReader(`{"response":{"player_count":0,"result":1}}`)),
		Request: req,
	}, nil
}
