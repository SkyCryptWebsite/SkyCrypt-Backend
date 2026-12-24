package wrapped

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"skycrypt/src/security"
	"skycrypt/src/utility"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maintainEvery   = 10 * time.Minute
	maintainTimeout = 5 * time.Minute
	alertEvery      = 24 * time.Hour

	// A Discord message goes out each time the database has grown by this much, as a reminder to copy it somewhere.
	sizeMilestone = 1_000_000_000

	stateSize = "size milestone"
)

// maintain reports size milestones and creates the tables again when they were dropped.
func maintain(databaseURL string) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), maintainTimeout)
		pool, err := heal(ctx, databaseURL)
		if err == nil {
			err = reportSize(ctx, pool, sizeMilestone)
		}
		cancel()
		if err != nil {
			reason := security.RedactError(err)
			fmt.Printf("[WRAPPED] %v\n", reason)
			alertOnce("maintain", fmt.Sprintf("Wrapped has a problem: %v", reason))
		}
		time.Sleep(maintainEvery)
	}
}

// heal checks the tables and creates the database and tables again if they are gone.
func heal(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	pool, err := current()
	if err != nil {
		return nil, err
	}
	var hasSnapshots, hasState bool
	err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM snapshots), EXISTS (SELECT 1 FROM state)`).Scan(&hasSnapshots, &hasState)
	if err == nil {
		return pool, nil
	}
	if !isMissing(err) {
		return nil, err
	}

	fresh, err := Open(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	active.Store(fresh)
	go pool.Close()
	message := "The Wrapped data was gone, so its tables were created again, empty. Restore your last copy."
	fmt.Printf("[WRAPPED] %s\n", message)
	alertOnce("wiped", message)
	return fresh, nil
}

// reportSize posts to Discord when the database passed another milestone.
func reportSize(ctx context.Context, pool *pgxpool.Pool, milestone int64) error {
	var size int64
	if err := pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&size); err != nil {
		return err
	}
	reached := size / milestone
	if reached == 0 {
		return nil
	}
	// Of several hosts on one database, only the one that moves the milestone posts.
	tag, err := pool.Exec(ctx, `INSERT INTO state (name, detail) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET at = now(), detail = excluded.detail WHERE state.detail::bigint < excluded.detail::bigint`,
		stateSize, strconv.FormatInt(reached, 10))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	text, err := Status(ctx, pool)
	if err != nil {
		return err
	}
	fmt.Printf("[WRAPPED] the database passed %d GB\n", reached)
	Notify(fmt.Sprintf("Wrapped passed **%d GB**. Time to copy it somewhere safe.\n%s", reached, text))
	return nil
}

// Status says how much is stored.
func Status(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var rows, size int64
	var newest *time.Time
	err := pool.QueryRow(ctx, `SELECT count(*), max(day) FILTER (WHERE day <= current_date), pg_database_size(current_database())
		FROM snapshots`).Scan(&rows, &newest, &size)
	if err != nil {
		return "", err
	}
	text := fmt.Sprintf("**Saved:** %s player snapshots\n**Size:** %.2f GB", thousands(rows), float64(size)/1e9)
	if newest != nil {
		text += "\n**Newest snapshot:** " + newest.Format("Monday, 2 January 2006")
	}
	return text, nil
}

// Notify posts a message about the Wrapped data to Discord, if a webhook is set.
func Notify(text string) {
	if os.Getenv("DISCORD_WEBHOOK") == "" {
		return
	}
	if err := utility.SendWebhookMessage("Wrapped data", text); err != nil {
		fmt.Printf("[WRAPPED] could not send a message: %v\n", security.RedactError(err))
	}
}

var alerts sync.Map // name -> time.Time

// alertOnce notifies at most once a day per name. It is kept in memory, since the database may be what is broken.
func alertOnce(name, text string) {
	if last, ok := alerts.Load(name); ok && time.Since(last.(time.Time)) < alertEvery {
		return
	}
	alerts.Store(name, time.Now())
	Notify("⚠️ " + text)
}

func thousands(n int64) string {
	text := fmt.Sprint(n)
	for i := len(text) - 3; i > 0; i -= 3 {
		text = text[:i] + "," + text[i:]
	}
	return text
}
