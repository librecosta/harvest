package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/librecosta/harvest/db"
	"github.com/librecosta/harvest/internal/config"
	"github.com/librecosta/harvest/internal/provider"
)

func Migrate(ctx context.Context, cfg config.Database, action string, out io.Writer) error {
	return migrate(ctx, cfg, action, out, db.Migrations, versionTable, checkTarget)
}

func migrate(ctx context.Context, cfg config.Database, action string, out io.Writer, sources fs.FS, versionTable string, check func(context.Context, *pgxpool.Pool) error) error {
	pool, err := open(ctx, cfg, action == "status")
	if err != nil {
		return err
	}
	defer pool.Close()
	if check != nil {
		if err := check(ctx, pool); err != nil {
			return err
		}
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return errors.New("cannot initialize migration lock")
	}

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, sources,
		goose.WithTableName(versionTable),
		goose.WithGoMigrations(goose.NewGoMigration(3, &goose.GoFunc{RunTx: backfillWebDomains}, nil)),
		goose.WithSessionLocker(locker), goose.WithSlog(slog.New(slog.DiscardHandler)))
	if errors.Is(err, goose.ErrNoMigrations) {
		_, err = fmt.Fprintln(out, "No Harvest migrations.")
		return err
	}
	if err != nil {
		return errors.New("cannot load embedded Goose migrations")
	}

	if action == "up" {
		applied, err := provider.Up(ctx)
		if err != nil {
			return fmt.Errorf("Goose up failed after applying %d migrations", len(applied))
		}
		_, err = fmt.Fprintf(out, "Applied %d Harvest migrations.\n", len(applied))
		return err
	}
	// Goose Status initializes metadata on an unmigrated database. Report
	// the bundled sources directly until an explicit up creates that table.
	var initialized bool
	err = pool.QueryRow(ctx, "SELECT pg_catalog.to_regclass($1) IS NOT NULL", versionTable).Scan(&initialized)
	if err != nil {
		return errors.New("cannot inspect Goose migration metadata")
	}
	if !initialized {
		for _, source := range provider.ListSources() {
			if _, err := fmt.Fprintf(out, "%d pending\n", source.Version); err != nil {
				return err
			}
		}
		return nil
	}
	statuses, err := provider.Status(ctx)
	if err != nil {
		return errors.New("cannot read Goose migration status")
	}
	for _, status := range statuses {
		if _, err := fmt.Fprintf(out, "%d %s\n", status.Source.Version, status.State); err != nil {
			return err
		}
	}
	return nil
}

// Backfill uses the same public-suffix rules as inventory sync. Existing
// members get the new result scope and their consumers take a fresh snapshot.
func backfillWebDomains(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT m.canonical_source_key FROM harvest_v2.source_members m
		JOIN harvest_v2.product_sources p ON p.id = m.product_source_id WHERE p.provider = 'web'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys, dns, rdap []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		host, domain := provider.WebDomainKeys(key)
		keys, dns, rdap = append(keys, key), append(dns, host), append(rdap, domain)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(keys) > 0 {
		_, err = tx.ExecContext(ctx, `
			UPDATE harvest_v2.source_members m SET dns_key = nullif(keys.dns, ''), rdap_key = nullif(keys.rdap, '')
			FROM unnest($1::text[], $2::text[], $3::text[]) AS keys(origin, dns, rdap)
			WHERE m.canonical_source_key = keys.origin`, keys, dns, rdap)
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE harvest_v2.product_sources SET member_version = member_version + 1 WHERE provider = 'web'`)
	return err
}
