// Package store keeps the last good Hypixel and Mojang data in Postgres. It serves it when Hypixel fails and to API
// keys that may only read cached data, and it is the source for leaderboards.
//
// Profiles are stored once per profile, not once per player who looked them up, with the inventory NBT unpacked so
// zstd (with a dictionary trained on stored data) can compress it. Light rows (players, profiles, members, stats) are
// kept; the compressed blobs are evicted least recently used first to stay under STORAGE_LIMIT_GB.
//
// Requests only read. They queue writes in Redis, and background workers do all the packing, compressing and writing.
package store

import (
	"context"
	"sync/atomic"
	"time"

	"skycrypt/src/db"
	"skycrypt/src/wrapped"

	"github.com/jackc/pgx/v5/pgxpool"
)

var enabled atomic.Bool

// Init prepares the store once Postgres is connected: it migrates the schema and starts the background workers.
func Init(ctx context.Context) error {
	pool := db.Postgres()
	if pool == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	if err := migrate(ctx, pool); err != nil {
		return err
	}
	if err := loadDicts(ctx, pool); err != nil {
		return err
	}
	if _, epoch, err := schemaState(ctx, pool); err == nil {
		recordEpoch(epoch)
	}
	enabled.Store(true)
	logStarted(latestVersion())

	go runIngest()
	go runEviction()
	go runDictTraining()
	go runArchive()
	warnAboutEviction(ctx)
	go runStatsBackfill()
	wrapped.Start()
	go runWrappedCopy()
	go runLeaderboards()
	go runHealthCheck()
	return nil
}

// postgres returns the pool when the store is usable.
func postgres() *pgxpool.Pool {
	if !enabled.Load() {
		return nil
	}
	return db.Postgres()
}
