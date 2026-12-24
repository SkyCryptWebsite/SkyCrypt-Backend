// Package wrapped keeps snapshots of every player's stats, on the 1st of every month, for the monthly
// and yearly Wrapped to compare.
//
// It has its own database, apart from the store's, so evicting, resetting or dropping the store never touches it.
// Nothing in it is ever deleted. The store reads the stats out of Hypixel's responses and passes them to Save.
package wrapped

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"skycrypt/src/db"
	"skycrypt/src/security"
	"skycrypt/src/telemetry"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultDatabase = "skycrypt_backend_wrapped"
	retryEvery      = 30 * time.Second
	setupTimeout    = time.Minute

	// schemaLock is a fixed pg_advisory_lock key, so two hosts starting at once don't both create the tables.
	schemaLock = 0x77726170 // "wrap"
	copyLock   = 0x77726171
	// profileLockSpace is the first key of every per-profile lock ("WR").
	profileLockSpace = 0x5752
)

//go:embed schema.sql
var schema string

var active atomic.Pointer[pgxpool.Pool]

// DatabaseURL is WRAPPED_DATABASE_URL, or the skycrypt_backend_wrapped database on the server of DATABASE_URL.
func DatabaseURL() (string, error) {
	if own := os.Getenv("WRAPPED_DATABASE_URL"); own != "" {
		return own, nil
	}
	main := os.Getenv("DATABASE_URL")
	if main == "" {
		return "", errors.New("neither WRAPPED_DATABASE_URL nor DATABASE_URL is set")
	}
	if !strings.Contains(main, "://") {
		// The last dbname in a key=value string wins.
		return main + " dbname=" + defaultDatabase, nil
	}
	parsed, err := url.Parse(main)
	if err != nil {
		return "", errors.New("DATABASE_URL is not a valid URL")
	}
	parsed.Path = "/" + defaultDatabase
	return parsed.String(), nil
}

// Open connects to the Wrapped database and creates it and its tables if they don't exist.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, errors.New("the Wrapped database URL is not valid")
	}
	config.MaxConns = 4
	if telemetry.Enabled() {
		config.ConnConfig.Tracer = telemetry.PostgresTracer{}
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}

	err = pool.Ping(ctx)
	if db.IsMissingDatabase(err) {
		if _, createErr := db.EnsureDatabase(ctx, databaseURL); createErr != nil {
			err = fmt.Errorf("the database %q doesn't exist and could not be created (%w); as a superuser, run: CREATE DATABASE %q OWNER %q",
				config.ConnConfig.Database, createErr, config.ConnConfig.Database, config.ConnConfig.User)
		} else {
			err = pool.Ping(ctx)
		}
	}
	if err == nil {
		err = createTables(ctx, pool)
	}
	if err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func createTables(ctx context.Context, pool *pgxpool.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, schemaLock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

// Start connects in the background, retrying until it works, and then reports its size. Only the process that
// ingests calls it.
func Start() {
	databaseURL, err := DatabaseURL()
	if err != nil {
		fmt.Printf("[WRAPPED] OFF: %v\n", err)
		return
	}
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
			pool, err := Open(ctx, databaseURL)
			cancel()
			if err == nil {
				active.Store(pool)
				fmt.Printf("[WRAPPED] on: database %q\n", pool.Config().ConnConfig.Database)
				maintain(databaseURL)
				return
			}
			reason := security.RedactError(err)
			fmt.Printf("[WRAPPED] not saving anything yet: %v\n", reason)
			alertOnce("start", fmt.Sprintf("Wrapped is not saving anything: %v", reason))
			time.Sleep(retryEvery)
		}
	}()
}

// Use makes Save and the rest work on pool. Tests and Start.
func Use(pool *pgxpool.Pool) { active.Store(pool) }

// Enabled reports whether the database is connected.
func Enabled() bool { return active.Load() != nil }

func current() (*pgxpool.Pool, error) {
	if pool := active.Load(); pool != nil {
		return pool, nil
	}
	return nil, errors.New("the Wrapped database is not connected")
}

// isMissing reports an error from a table or database that doesn't exist.
func isMissing(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3D000")
}

// State returns what was remembered under name, "" for nothing.
func State(ctx context.Context, name string) (string, error) {
	pool, err := current()
	if err != nil {
		return "", err
	}
	var detail string
	err = pool.QueryRow(ctx, `SELECT detail FROM state WHERE name = $1`, name).Scan(&detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return detail, err
}

// SetState remembers detail under name.
func SetState(ctx context.Context, name, detail string) error {
	pool, err := current()
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `INSERT INTO state (name, detail) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET at = now(), detail = excluded.detail`, name, detail)
	return err
}

// LockCopy lets one process at a time copy stored players in. ok is false when another one is.
func LockCopy(ctx context.Context) (release func(), ok bool, err error) {
	pool, err := current()
	if err != nil {
		return nil, false, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, copyLock).Scan(&ok); err != nil || !ok {
		conn.Release()
		return nil, false, err
	}
	return func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, copyLock)
		conn.Release()
	}, true, nil
}

// Reachable reports whether the database answers.
func Reachable(ctx context.Context) bool {
	pool := active.Load()
	return pool != nil && pool.Ping(ctx) == nil
}
