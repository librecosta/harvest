package center

import (
	"cmp"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/gofiber/fiber/v3"
	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
)

func TestNativeRunHistory(t *testing.T) {
	if *nativeConfig == "" {
		t.Skip("explicit disposable Harvest config required")
	}
	cfg, err := config.LoadV2Center(*nativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("dedicated loopback *_native_test database required")
	}
	ctx := t.Context()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	at := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	ids := []uuid.UUID{uuid.NewV7(), uuid.NewV7(), uuid.NewV7()}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return cmp.Compare(a.String(), b.String()) })
	plan, first, second, third := uuid.NewV7(), ids[0], ids[1], ids[2]
	if _, err := pool.Exec(ctx, `INSERT INTO harvest_v2.collection_plans (id, provider, kind, enabled, schedule, scopes,next_slot_at)
		VALUES ($1,'steam','steam.assets',false,'{}','[]',$2)`, plan, at); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, `DELETE FROM harvest_v2.collection_plans WHERE id=$1`, plan); err != nil {
			t.Error(err)
		}
	}()
	defer func() {
		if _, err := pool.Exec(ctx, `DELETE FROM harvest_v2.collection_runs WHERE id = ANY($1::uuid[])`, []uuid.UUID{first, second, third}); err != nil {
			t.Error(err)
		}
	}()
	if _, err := pool.Exec(ctx, `INSERT INTO harvest_v2.collection_runs
		(id, plan_id, provider, kind, execution, scopes, window_start, window_end, created_at, state, result, finished_at, work_count, partial_count)
		VALUES ($1,$4,'steam','steam.assets','scheduled','[]',$5,$5::timestamptz + interval '1 hour',$5,'finished','partial',$5,1,1),
		       ($2,NULL,'web','web.http','prefill','[]',$5,$5::timestamptz + interval '1 hour',$5,'running',NULL,NULL,2,0),
		       ($3,NULL,'steam','steam.details','manual','[]',$5,$5::timestamptz + interval '1 hour',$5,'preparing',NULL,NULL,0,0)`,
		first, second, third, plan, at); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO harvest_v2.run_items (id, run_id, canonical_source_key, scope_key, scope, state, finished_at)
		VALUES ($1,$2,'https://example.org','','{}','completed',$3)`, uuid.NewV7(), second, at); err != nil {
		t.Fatal(err)
	}

	a := newAPI(pool, cfg.Auth)
	app := fiber.New()
	a.register(app, nil)
	get := func(params url.Values, authorized bool, want int) collection.RunHistoryPage {
		t.Helper()
		params.Set("from", at.Format(time.RFC3339))
		req := httptest.NewRequest(http.MethodGet, "/internal/v2/management/runs?"+params.Encode(), nil)
		if authorized {
			req.Header.Set("Authorization", "Bearer "+cfg.Auth.Operators[0].Token)
		}
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("GET %s: status %d, want %d", req.URL.Path, res.StatusCode, want)
		}
		var page collection.RunHistoryPage
		if want == http.StatusOK {
			if err := json.UnmarshalRead(res.Body, &page); err != nil {
				t.Fatal(err)
			}
		}
		return page
	}
	get(url.Values{}, false, 401)
	get(url.Values{"after": {"bad"}}, true, 400)
	get(url.Values{"limit": {"51"}}, true, 400)
	page := get(url.Values{"limit": {"2"}}, true, 200)
	if ids := runHistoryIDs(page); !slices.Equal(ids, []uuid.UUID{third, second}) || page.NextPage == "" ||
		page.Items[1].CompletedCount != 1 || page.Items[1].WorkCount != 2 {
		t.Fatalf("first history page or live progress disagrees: %+v", page)
	}
	older := get(url.Values{"limit": {"2"}, "after": {page.NextPage}}, true, 200)
	if ids := runHistoryIDs(older); !slices.Equal(ids, []uuid.UUID{first}) || older.NextPage != "" {
		t.Fatalf("cursor did not preserve rows sharing a timestamp: %+v", older)
	}
	for _, item := range []struct {
		query url.Values
		ids   []uuid.UUID
	}{
		{url.Values{"view": {"active"}, "plan": {"on-demand"}}, []uuid.UUID{third, second}},
		{url.Values{"execution": {"prefill"}, "kind": {"web.http"}}, []uuid.UUID{second}},
		{url.Values{"view": {"attention"}, "plan": {plan.String()}}, []uuid.UUID{first}},
		{url.Values{"view": {"attention"}, "kind": {"web.http"}}, []uuid.UUID{}},
	} {
		got := get(item.query, true, 200)
		if !slices.Equal(runHistoryIDs(got), item.ids) || got.Items == nil {
			t.Fatalf("unexpected filtered history: %+v", got)
		}
	}
}

func runHistoryIDs(page collection.RunHistoryPage) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(page.Items))
	for _, run := range page.Items {
		ids = append(ids, run.ID)
	}
	return ids
}
