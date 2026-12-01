package database

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/librecosta/harvest/db"
	"github.com/librecosta/harvest/internal/config"
)

const v2VersionTable = "public.harvest_v2_goose"

func MigrateV2(ctx context.Context, cfg config.Database, action string, out io.Writer) error {
	return migrate(ctx, cfg, action, out, db.V2Migrations, v2VersionTable, checkV2Target)
}

// A new V2 database may have Goose metadata from a partially applied V2
// migration. Other application schemas and unrelated objects are rejected.
func checkV2Target(ctx context.Context, pool *pgxpool.Pool) error {
	var otherObjects bool
	err := pool.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM pg_catalog.pg_namespace
			WHERE nspname NOT IN ('public', 'information_schema', 'harvest_v2')
			AND nspname NOT LIKE 'pg\_%')
		OR EXISTS (SELECT FROM pg_catalog.pg_class c
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relkind IN ('r','p','v','m','f','S')
			AND c.relname NOT IN ('harvest_v2_goose', 'harvest_v2_goose_id_seq'))`).Scan(&otherObjects)
	if err != nil {
		return errors.New("cannot verify the Harvest V2 database target")
	}
	if otherObjects {
		return errors.New("Harvest V2 requires a dedicated database; existing application objects were found")
	}
	return nil
}

func CheckV2Schema(ctx context.Context, pool *pgxpool.Pool) error {
	var version int64
	var applied, tablesPresent bool
	const expected = 5
	err := pool.QueryRow(ctx, `SELECT version_id, is_applied,
		pg_catalog.to_regclass('harvest_v2.product_sources') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.source_members') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.collection_plans') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.collection_runs') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.run_items') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_heads') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_buffer') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.current_results') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.work_receipts') IS NOT NULL
		AND pg_catalog.to_regclass('harvest_v2.result_retention') IS NOT NULL
		FROM public.harvest_v2_goose ORDER BY id DESC LIMIT 1`).Scan(&version, &applied, &tablesPresent)
	if err != nil || !applied || !tablesPresent || version != expected {
		return fmt.Errorf("Harvest V2 schema unavailable or incompatible; verify explicit Goose migration status (expected %d)", expected)
	}
	return nil
}
