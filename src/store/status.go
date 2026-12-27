package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"skycrypt/src/db"
	"skycrypt/src/utility"
)

// The store is optional, so the backend runs without it. That makes a missing DATABASE_URL easy to miss, since
// everything else works; these logs say plainly when it is off, why, and what stops working.

const (
	healthCheckEvery    = 30 * time.Second
	unavailableLogEvery = time.Minute
	// Shorter outages, such as a Postgres restart, are only logged.
	reportOutageAfter = time.Minute
)

var (
	offReason   atomic.Pointer[string]
	lastOffLogs sync.Map // what -> time.Time
)

// Disable records why the store is off and prints it.
func Disable(reason string) {
	offReason.Store(&reason)
	fmt.Printf("[STORE] OFF: %s\n", oneLine(reason))
	fmt.Println("[STORE]   Without it: leaderboards answer 503, nothing is served when Hypixel or Mojang fail,")
	fmt.Println("[STORE]   and cache-only API keys get NOT_CACHED for everything not in Redis.")
	fmt.Println("[STORE]   Fix: set DATABASE_URL (see .env.example) to a reachable database and restart.")
}

// Status reports whether the store is on and, if not, why.
func Status() (bool, string) {
	if enabled.Load() {
		return true, ""
	}
	if reason := offReason.Load(); reason != nil {
		return false, *reason
	}
	return false, "the store has not started"
}

// LogUnavailable notes, at most once a minute per kind of request, that something failed because the store is off
// or unreachable.
func LogUnavailable(what string) {
	now := time.Now()
	if last, ok := lastOffLogs.Load(what); ok && now.Sub(last.(time.Time)) < unavailableLogEvery {
		return
	}
	lastOffLogs.Store(what, now)
	_, reason := Status()
	if enabled.Load() {
		reason = "Postgres or Redis didn't answer"
	}
	fmt.Printf("[STORE] %s failed: %s\n", what, oneLine(reason))
}

// oneLine keeps multi-line driver errors on the [STORE] line they belong to.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// logStarted prints what the store runs with, without credentials.
func logStarted(version int) {
	config := db.Postgres().Config().ConnConfig
	fmt.Printf("[STORE] on: database %q at %s:%d, schema v%d, %s limit, leaderboards keep the top %d\n",
		config.Database, config.Host, config.Port, version, formatBytes(storageLimit()), BoardSize())
}

// runHealthCheck pings Postgres and logs when it goes away and comes back. Writes fail and reads miss meanwhile;
// nothing else changes, so the backend keeps answering from Hypixel and Redis.
// It also brings the schema back when the database or its tables were dropped (see recovery.go).
func runHealthCheck() {
	var downSince time.Time
	reported := false
	for {
		select {
		case <-time.After(healthCheckEvery):
		case <-checkSchema:
		}
		pool := db.Postgres()
		ctx, cancel := context.WithTimeout(context.Background(), recoverTimeout)
		err := pool.Ping(ctx)
		if db.IsMissingDatabase(err) {
			if _, createErr := db.EnsureDatabase(ctx, databaseURL); createErr != nil {
				err = fmt.Errorf("%w; creating it failed: %v", err, createErr)
			} else {
				err = pool.Ping(ctx)
			}
		}

		switch {
		case err != nil && downSince.IsZero():
			downSince = time.Now()
			fmt.Printf("[STORE] lost Postgres: %s. Stored data, leaderboards and writes are unavailable until it is back.\n", oneLine(err.Error()))
		case err != nil && !reported && time.Since(downSince) >= reportOutageAfter:
			reported = true
			utility.ReportEvent(utility.Event{
				Level: utility.EventError, Icon: utility.IconOutage, Title: "Lost the database",
				Text: "Leaderboards and stored data are unavailable until it is back.", Code: oneLine(err.Error()),
			})
		case err == nil && !downSince.IsZero():
			fmt.Printf("[STORE] Postgres is back after %v\n", time.Since(downSince).Round(time.Second))
			if reported {
				utility.ReportEvent(utility.Event{
					Level: utility.EventGood, Icon: utility.IconGood, Title: "The database is back",
					Text: fmt.Sprintf("It was gone for **%v**.", time.Since(downSince).Round(time.Second)),
				})
			}
			downSince, reported = time.Time{}, false
		}
		if err == nil {
			if err := ensureSchema(ctx, pool); err != nil {
				fmt.Printf("[STORE] could not recreate the schema: %s\n", oneLine(err.Error()))
			}
		}
		cancel()
	}
}
