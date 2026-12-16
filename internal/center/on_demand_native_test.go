package center

import (
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/librecosta/harvest/internal/collection"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
)

func TestNativeOnDemandWorkSharing(t *testing.T) {
	if *nativeConfig == "" {
		t.Skip("requires a dedicated migrated loopback PostgreSQL database")
	}
	cfg, err := config.LoadV2Center(*nativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("expected a dedicated loopback database")
	}
	ctx := t.Context()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	service := collection.New(pool, nil)
	owner, other := uuid.NewV7(), uuid.NewV7()
	_, err = pool.Exec(ctx, `INSERT INTO harvest_v2.product_sources (id,product_key,provider,endpoint,credential_ref,enabled)
		VALUES ($1,'v2d-fixture','steam','http://127.0.0.1/cn','test',true), ($2,'v2d-fixture-other','steam','http://127.0.0.1/intl','test',true)`, owner, other)
	if err != nil {
		t.Fatal(err)
	}

	players := collection.RequestSpec{Execution: "manual", SourceKeys: []string{"620", "620"}, Kinds: []string{"steam.players"}}
	for _, intent := range []string{"initial", "prefill", "backfill", "scheduled"} {
		input := players
		input.Execution = intent
		if _, err := service.RequestCollection(ctx, owner, "steam", input); !errors.Is(err, collection.ErrInvalid) {
			t.Fatalf("%s bypassed inventory or operation constraints: %v", intent, err)
		}
	}
	if _, err := service.RequestCollection(ctx, owner, "steam", players); !errors.Is(err, collection.ErrInvalid) {
		t.Fatalf("unregistered manual source accepted: %v", err)
	}
	prefill, err := service.RequestCollection(ctx, owner, "steam", collection.RequestSpec{Execution: "prefill", SourceKeys: []string{"620"}})
	if err != nil || len(prefill.Items) != 2 {
		t.Fatalf("prefill: %+v, %v", prefill, err)
	}
	if _, err := service.GetCollectionRequest(ctx, other, "steam", prefill.ID); !errors.Is(err, collection.ErrNotFound) {
		t.Fatalf("cross-region request read: %v", err)
	}
	if _, err := service.Prefill(ctx, other, "steam", prefill.ID, "620"); !errors.Is(err, collection.ErrNotFound) {
		t.Fatalf("cross-region prefill read: %v", err)
	}
	var members int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM harvest_v2.source_members WHERE product_source_id=$1`, owner).Scan(&members); err != nil || members != 0 {
		t.Fatalf("prefill enrolled a source: %d, %v", members, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO harvest_v2.source_members VALUES ($1,'620'),($2,'620')`, owner, other); err != nil {
		t.Fatal(err)
	}

	plan, err := service.SavePlan(ctx, uuid.Nil(), 0, collection.PlanSpec{
		Provider: "steam", Kind: "steam.players", Enabled: true, Scopes: []collection.Scope{{}},
		Schedule: collection.ScheduleSpec{Type: "interval", Anchor: time.Now().UTC().Truncate(time.Hour), TimeZone: "UTC", IntervalSeconds: 3600},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := service.RequestCollection(ctx, owner, "steam", players)
	if err != nil || len(a.Items) != 1 {
		t.Fatalf("players request: %+v, %v", a, err)
	}
	full, err := service.RunNow(ctx, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var shared bool
	if err := pool.QueryRow(ctx, `SELECT shared_work_id IS NOT NULL FROM harvest_v2.run_items WHERE run_id=$1`, full.ID).Scan(&shared); err != nil || !shared {
		t.Fatalf("full Run did not share the pending immediate Work: %t, %v", shared, err)
	}

	players.Refresh = true
	b, err := service.RequestCollection(ctx, other, "steam", players)
	if err != nil || len(b.Items) != 1 || !b.Items[0].Reused {
		t.Fatalf("concurrent explicit refresh made a duplicate hourly Work: %+v, %v", b, err)
	}
	_, err = pool.Exec(ctx, `UPDATE harvest_v2.run_items SET state='completed',finished_at=clock_timestamp() WHERE run_id=$1`, a.Items[0].RunID)
	if err != nil {
		t.Fatal(err)
	}
	c, err := service.RequestCollection(ctx, owner, "steam", players)
	if err != nil || c.State != "completed" || !c.Items[0].Reused {
		t.Fatalf("completed current-hour sample was requested again: %+v, %v", c, err)
	}
	if err := service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := service.GetRun(ctx, full.ID)
	if err != nil || got.Result == nil || *got.Result != "completed" || got.CompletedCount != 1 {
		t.Fatalf("full Run did not reconcile shared work: %+v, %v", got, err)
	}
}
