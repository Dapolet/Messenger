package store

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"net/url"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// DB owns the connection pool plus lightweight migration bookkeeping.
type DB struct {
	Pool *pgxpool.Pool
}

func Open(ctx context.Context, url string) (*DB, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	slog.Info("store: connected to postgres", "url", sanitizeURL(url))
	return &DB{Pool: pool}, nil
}

// sanitizeURL hides credentials before they reach logs: no userinfo (the DSN
// password is the whole point of the string) and no query string, since opaque
// DSN parameters can carry their own credentials.
func sanitizeURL(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "<unparseable-dsn>"
	}
	u.User = nil
	u.RawQuery = ""
	return u.String()
}

func (db *DB) Close() { db.Pool.Close() }

// Ping reports liveness of the pooled connection for the readiness probe.
func (db *DB) Ping(ctx context.Context) error {
	return db.Pool.Ping(ctx)
}

// Migrate applies embedded migrations in filename order, one transaction each.
// A schema_migrations table guards against re-runs in a fresh-deploy world.
func (db *DB) Migrate(ctx context.Context) error {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("store: read migrations: %w", err)
	}

	if _, err := db.Pool.Exec(ctx, `
		create table if not exists schema_migrations (
			version    text primary key,
			applied_at timestamptz not null default now()
		)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		var applied bool
		if err := db.Pool.QueryRow(ctx,
			`select exists (select 1 from schema_migrations where version = $1)`, name,
		).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		if err := db.apply(ctx, name, string(body)); err != nil {
			return fmt.Errorf("store: migrate %s: %w", name, err)
		}
		slog.Info("store: applied migration", "version", name)
	}
	return nil
}

func (db *DB) apply(ctx context.Context, name, body string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, body); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`insert into schema_migrations (version) values ($1)`, name); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// WithTx runs fn inside a transaction on a dedicated connection.
func (db *DB) WithTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
