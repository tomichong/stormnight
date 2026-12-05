package postgres

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/00004_stormnight.sql
var migrations embed.FS

// Migrate adopts the starter bootstrap schema without rewriting historical migrations.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(6767004)`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS mm_schema_versions(version integer PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	sql, err := migrations.ReadFile("migrations/00004_stormnight.sql")
	if err != nil {
		return err
	}
	checksum := fmt.Sprintf("%x", sha256.Sum256(sql))
	var exists bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mm_schema_versions WHERE version=4)`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		var old string
		if err = tx.QueryRow(ctx, `SELECT checksum FROM mm_schema_versions WHERE version=4`).Scan(&old); err != nil {
			return err
		}
		if old != checksum {
			return fmt.Errorf("applied schema checksum differs; add a forward migration")
		}
	} else {
		if _, err = tx.Exec(ctx, string(sql)); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO mm_schema_versions(version,checksum) VALUES(4,$1)`, checksum); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
