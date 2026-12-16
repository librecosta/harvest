package database

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

const versionTable = "public.harvest_goose"

// A dedicated Harvest database may have Goose metadata from a partially applied V2
// migration. Other application schemas and unrelated objects are rejected.
func checkTarget(ctx context.Context, pool *pgxpool.Pool) error {
	var otherObjects bool
	err := pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM pg_catalog.pg_namespace
			WHERE nspname NOT IN ('public', 'information_schema', 'harvest_v2')
			AND nspname NOT LIKE 'pg\_%')
		OR EXISTS (SELECT FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relkind IN ('r','p','v','m','f','S')
			AND c.relname NOT IN ('harvest_goose', 'harvest_goose_id_seq'))`).Scan(&otherObjects)
	if err != nil {
		return errors.New("cannot verify the Harvest V2 database target")
	}
	if otherObjects {
		return errors.New("Harvest database contains legacy or unrelated application objects")
	}
	return nil
}

func CheckSchema(ctx context.Context, pool *pgxpool.Pool) error {
	var version int64
	var applied, tablesPresent bool
	const expected = 7
	err := pool.QueryRow(ctx, `SELECT version_id, is_applied,
		pg_catalog.to_regclass('harvest_v2.product_sources') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.source_members') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.collection_plans') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.collection_runs') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.steam_event_progress') IS NOT NULL
 AND pg_catalog.to_regclass('harvest_v2.collection_requests') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.collection_request_runs') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.run_items') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_heads') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_buffer') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.current_results') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.work_receipts') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_retention') IS NOT NULL
		FROM public.harvest_goose ORDER BY id DESC LIMIT 1`).Scan(&version, &applied, &tablesPresent)
	if err != nil || !applied || !tablesPresent || version != expected {
		return fmt.Errorf("Harvest schema unavailable or incompatible; verify explicit Goose migration status (expected %d)", expected)
	}
	return nil
}
