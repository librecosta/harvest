package collection

import (
	"context"
	"flag"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/database"
	"github.com/librecosta/harvest/internal/database/queries"
)

var partialNativeConfig = flag.String("v2-config", "", "explicit migrated disposable Harvest V2 Center YAML")

func nativeCollectionPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if *partialNativeConfig == "" {
		t.Skip("requires an explicitly migrated disposable PostgreSQL database")
	}
	cfg, err := config.LoadV2Center(*partialNativeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database.Host != "127.0.0.1" || !strings.HasSuffix(cfg.Database.Name, "_native_test") {
		t.Fatal("requires a dedicated loopback database ending _native_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool, err := database.Open(ctx, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := database.CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestNativeSteamRequestedPlanWork(t *testing.T) {
	pool := nativeCollectionPool(t)
	ctx := t.Context()
	for _, intent := range []string{"manual", "initial"} {
		t.Run(intent, func(t *testing.T) {
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			tx, err := pool.Begin(ctx)
			check(err)
			defer tx.Rollback(ctx)
			exec := func(statement string, args ...any) {
				t.Helper()
				_, err := tx.Exec(ctx, statement, args...)
				check(err)
			}
			owner, plan, run, demand, requested := uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
			exec(`INSERT INTO harvest_v2.product_sources(id,product_key,provider,endpoint,credential_ref,enabled)
				VALUES($1,'steam-test','steam','http://127.0.0.1/inventory','fixture',true)`, owner)
			exec(`INSERT INTO harvest_v2.collection_plans(id,provider,kind,enabled,schedule,scopes,next_slot_at)
				VALUES($1,'steam','steam.assets',true,'{}','[{}]',now())`, plan)
			exec(`INSERT INTO harvest_v2.collection_runs(id,plan_id,provider,kind,execution,scopes,window_start,window_end,state)
				VALUES($1,$2,'steam','steam.assets','scheduled','[{}]',now(),now()+interval '1 hour','running'),
				($3,NULL,'steam','steam.assets',$4,'[{}]',now(),now()+interval '1 hour','running')`, run, plan, demand, intent)
			exec(`INSERT INTO harvest_v2.run_sources(run_id,canonical_source_key,product_source_id)
				VALUES($1,'440',$3),($1,'620',$3),($2,'620',$3)`, run, demand, owner)
			exec(`INSERT INTO harvest_v2.run_items(id,run_id,canonical_source_key,scope_key,scope,available_at)
				VALUES(uuidv7(),$1,'440','','{}',now()-interval '30 minutes'),
				($2,$1,'620','','{}',now()-interval '3 minutes'),(uuidv7(),$3,'620','','{}',now())`, run, requested, demand)
			q := queries.New(tx)
			check(shareWork(ctx, q, demand, true, true))
			pick, err := q.PickCollectionRun(ctx, queries.PickCollectionRunParams{PriorityOrder: dispatchOrder(1), Kinds: []string{"steam.assets"}, RequestLimits: []byte("{}")})
			check(err)
			if pick.ID != run || pick.PromotedID == nil || *pick.PromotedID != requested {
				t.Fatalf("wrong promotion %+v", pick)
			}
		})
	}
}

func TestNativePartialWorkRun(t *testing.T) {
	pool := nativeCollectionPool(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	q := queries.New(tx)
	_, err = tx.Exec(ctx, `
		INSERT INTO harvest_v2.collection_plans(id, provider, kind, enabled, schedule, scopes, next_slot_at)
		VALUES ($1, 'web', 'web.http', false, '{}', '[{}]', clock_timestamp())
		ON CONFLICT (provider, kind) DO NOTHING`, uuid.NewV7())
	if err != nil {
		t.Fatal(err)
	}
	run, partial, failed := uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	_, err = tx.Exec(ctx, `
		INSERT INTO harvest_v2.collection_runs(id, plan_id, provider, kind, plan_revision, scopes, window_start, window_end, state, source_count, work_count)
		SELECT $1, p.id, p.provider, p.kind, p.revision, '[{}]', clock_timestamp(), clock_timestamp() + interval '1 hour', 'running', 2, 2
		FROM harvest_v2.collection_plans p WHERE p.provider='web' AND p.kind='web.http'`, run)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO harvest_v2.run_items(id, run_id, canonical_source_key, scope_key, scope, state, finished_at, reason, attempts, lease_generation)
		VALUES ($1, $3, 'http://partial.example.net', '', '{}', 'partial', clock_timestamp(), 'non_html', 1, 1),
		       ($2, $3, 'http://failed.example.net', '', '{}', 'failed', clock_timestamp(), 'source_missing', 1, 1)`, partial, failed, run)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := q.SaveWorkReceipt(ctx, queries.SaveWorkReceiptParams{WorkID: partial, LeaseGeneration: 1,
		LeaseID: uuid.NewV7(), LeaseOwner: "work-fixture", Digest: make([]byte, 32), WorkState: "partial", ResultState: "partial"})
	if err != nil || receipt.WorkState != "partial" || receipt.ResultState != "partial" {
		t.Fatalf("partial receipt was not persisted: %+v (%v)", receipt, err)
	}
	progress, err := q.CollectionRunProgress(ctx, run)
	if err != nil || progress.Completed != 0 || progress.Partial != 1 || progress.Failed != 1 {
		t.Fatalf("invalid live progress: %+v (%v)", progress, err)
	}
	if err := q.FinishCollectionRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	stored, err := q.GetCollectionRun(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	model, err := runModel(stored)
	if err != nil || model.State != "finished" || model.Result == nil || *model.Result != "partial" ||
		model.CompletedCount != 0 || model.PartialCount != 1 || model.FailedCount != 1 {
		t.Fatalf("invalid terminal progress: %+v (%v)", model, err)
	}
}
