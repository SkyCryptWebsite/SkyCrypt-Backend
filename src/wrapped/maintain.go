package wrapped

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"skycrypt/src/security"
	"skycrypt/src/utility"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maintainEvery   = 10 * time.Minute
	maintainTimeout = 5 * time.Minute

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
			reportProblem("Wrapped has a problem", "", reason.Error())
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
	fmt.Println("[WRAPPED] the data was gone, so the tables were created again, empty")
	reportProblem("The Wrapped data was gone", "Its tables were created again, empty. **Restore your last copy.**", "")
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
	text, err := status(ctx, pool)
	if err != nil {
		return err
	}
	fmt.Printf("[WRAPPED] the database passed %d GB\n", reached)
	if err := utility.SendEvent(utility.Event{
		Icon: utility.IconWrapped, Title: fmt.Sprintf("Wrapped passed %d GB", reached), Text: text + " Time to copy it somewhere safe.",
	}); err != nil {
		fmt.Printf("[WRAPPED] could not post the size: %v\n", err)
	}
	return nil
}

// status says how much is stored.
func status(ctx context.Context, pool *pgxpool.Pool) (string, error) {
	var rows int64
	var newest *time.Time
	if err := pool.QueryRow(ctx, `SELECT count(*), max(day) FILTER (WHERE day <= current_date) FROM snapshots`).Scan(&rows, &newest); err != nil {
		return "", err
	}
	text := fmt.Sprintf("It holds **%s** player snapshots", utility.AddCommas(int(rows)))
	if newest != nil {
		text += ", the newest from **" + newest.Format("2 January 2006") + "**"
	}
	return text + ".", nil
}

// reportProblem posts at most once a day per title.
func reportProblem(title, text, code string) {
	utility.ReportEventEvery(24*time.Hour, utility.Event{Level: utility.EventError, Icon: utility.IconOutage, Title: title, Text: text, Code: code})
}
