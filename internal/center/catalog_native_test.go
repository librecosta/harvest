package center

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/collectors"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/database/v2queries"
)

type steamCatalogFixture func(*http.Request) (*http.Response, error)

func (f steamCatalogFixture) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestNativeV2SteamCatalog(t *testing.T) {
	if *nativeConfig == "" {
		t.Skip("requires an explicitly migrated disposable PostgreSQL 18 database")
	}
	cfg, err := config.LoadV2Center(*nativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("native test requires a dedicated loopback *_native_test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := database.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	q := v2queries.New(pool)
	head, err := q.GetResultHead(ctx, "steam")
	if err != nil {
		t.Fatal(err)
	}
	service := collection.New(pool, nil)
	plan, err := service.SavePlan(ctx, uuid.Nil(), 0, collection.PlanSpec{
		Provider: "steam", Kind: "steam.catalog", Enabled: true,
		Schedule: collection.ScheduleSpec{Type: collection.FixedInterval, TimeZone: "UTC", Anchor: time.Now().UTC().Truncate(time.Hour), IntervalSeconds: 3600},
		Scopes:   []collection.Scope{{EgressRegion: "CN"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	run, err := service.RunNow(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	prepared, err := service.GetRun(ctx, run.ID)
	if err != nil || prepared.SourceCount != 1 || prepared.WorkCount != 1 || prepared.State != "running" {
		t.Fatalf("standalone Catalog did not prepare one source and one initial Work: %+v (%v)", prepared, err)
	}
	var frozen int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM harvest_v2.run_sources WHERE run_id = $1`, run.ID).Scan(&frozen); err != nil || frozen != 0 {
		t.Fatalf("Catalog acquired product membership: %d (%v)", frozen, err)
	}
	const firstID, secondID = 4_290_000_010, 4_290_000_020
	const worker = "catalog-native-fixture"
	modified := time.Now().Add(-time.Minute).Unix()
	for _, page := range []struct {
		after, appID int64
		more         bool
		name         string
	}{
		{0, firstID, true, "  First   Game  "},
		{firstID, secondID, false, "Second Game"},
	} {
		work, err := service.ClaimReserved(ctx, worker, collection.ClaimRoute{Region: "US", Set: "INTL"}, []string{"steam.catalog"}, 10*time.Second, nil)
		if err != nil || len(work) != 1 || work[0].RunID != run.ID || work[0].CanonicalSourceKey != "public" {
			t.Fatalf("Catalog claim: %+v (%v)", work, err)
		}
		item := work[0]
		var calls int
		fixture := steamCatalogFixture(func(req *http.Request) (*http.Response, error) {
			calls++
			url := req.URL
			if req.Method != http.MethodGet || url.Host != "partner.steam-api.com" || url.Path != "/IStoreService/GetAppList/v1/" ||
				url.Query().Get("last_appid") != strconv.FormatInt(page.after, 10) || url.Query().Get("max_results") != "64" {
				t.Errorf("unexpected Catalog request path or cursor: %s", url.RequestURI())
				return nil, fmt.Errorf("unexpected fixture request")
			}
			body := fmt.Sprintf(`{"response":{"apps":[{"appid":%d,"name":%q,"last_modified":%d,"price_change_number":18446744073709551615}],"have_more_results":%t,"last_appid":%d}}`, page.appID, page.name, modified, page.more, page.appID)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		result, err := collectors.Collect(ctx, collectors.Request{Provider: item.Provider, Kind: item.Kind,
			Key: item.CanonicalSourceKey, Scope: collectors.Scope(item.Scope), Params: item.Params}, fixture)
		if err != nil || calls != 1 || result.State != "succeeded" {
			t.Fatalf("Catalog provider fixture: %+v, requests %d (%v)", result, calls, err)
		}
		result.EgressRegion = "us"
		receipt, err := service.Submit(ctx, worker, "US", item.LeaseToken, result)
		if err != nil || receipt.WorkState != "completed" {
			t.Fatalf("Catalog submit: %+v (%v)", receipt, err)
		}
		if replay, err := service.Submit(ctx, worker, "US", item.LeaseToken, result); err != nil || replay != receipt {
			t.Fatalf("Catalog replay: %+v (%v)", replay, err)
		}
	}
	if err := service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	finished, err := service.GetRun(ctx, run.ID)
	if err != nil || finished.WorkCount != 2 || finished.CompletedCount != 2 || finished.Result == nil || *finished.Result != "completed" {
		t.Fatalf("Catalog final run: %+v (%v)", finished, err)
	}
	entries, err := service.ListCatalog(ctx, firstID-1, 2)
	if err != nil || len(entries) != 2 || entries[0].AppID != firstID || entries[1].AppID != secondID ||
		entries[0].Name != "First Game" || entries[1].Name != "Second Game" || entries[0].LastModified != modified ||
		entries[0].PriceChangeNumber != "18446744073709551615" {
		t.Fatalf("Catalog upsert: %+v (%v)", entries, err)
	}
	if cursor, err := q.GetSteamCatalogCursor(ctx); err != nil || cursor != 0 {
		t.Fatalf("completed Catalog cursor: %d (%v)", cursor, err)
	}
	if afterward, err := q.GetResultHead(ctx, "steam"); err != nil || head.Position != afterward.Position {
		t.Fatalf("Catalog changed product result position: before %+v, after %+v (%v)", head, afterward, err)
	}
	var members int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM harvest_v2.source_members WHERE canonical_source_key IN ($1, $2)`,
		strconv.FormatInt(firstID, 10), strconv.FormatInt(secondID, 10)).Scan(&members)
	if err != nil || members != 0 {
		t.Fatalf("Catalog adopted discovered AppIDs for a product: %d (%v)", members, err)
	}
}
