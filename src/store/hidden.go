package store

import (
	"context"
	"fmt"
	"time"

	"skycrypt/src/utility"
)

// HiddenPlayer is a player kept off the leaderboards.
type HiddenPlayer struct {
	UUID     string
	Username string
	Reason   string
	HiddenAt time.Time
}

// HidePlayer takes a player off every leaderboard until UnhidePlayer. Their coops' profile entries stay.
func HidePlayer(ctx context.Context, uuidText, reason string) error {
	event := utility.Event{Level: utility.EventWarning, Icon: utility.IconRemoved, Title: "%s was removed from the leaderboards"}
	if reason != "" {
		event.Text = "Reason: **" + utility.EscapeMarkdown(reason) + "**"
	}
	return setHidden(ctx, uuidText, event, `INSERT INTO lb_hidden (uuid, reason) VALUES ($1, $2)
		ON CONFLICT (uuid) DO UPDATE SET reason = excluded.reason WHERE lb_hidden.reason <> excluded.reason`, reason)
}

// UnhidePlayer puts a player back on the leaderboards.
func UnhidePlayer(ctx context.Context, uuidText string) error {
	return setHidden(ctx, uuidText, utility.Event{Level: utility.EventGood, Icon: utility.IconRestored, Title: "%s is back on the leaderboards"},
		`DELETE FROM lb_hidden WHERE uuid = $1`)
}

// setHidden runs a change to lb_hidden, whose first parameter is the player, and reports it to Discord if it changed
// anything. The event's title has a %s for their name.
func setHidden(ctx context.Context, uuidText string, event utility.Event, change string, args ...any) error {
	uuid, err := parseUUID(uuidText)
	if err != nil {
		return err
	}
	pool := postgres()
	if pool == nil {
		return ErrUnavailable
	}
	tag, err := pool.Exec(ctx, change, append([]any{uuid}, args...)...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		id := formatUUID(uuid)
		name := id
		var username string
		if err := pool.QueryRow(ctx, `SELECT coalesce(username, '') FROM players WHERE uuid = $1`, uuid).Scan(&username); err == nil && username != "" {
			name = username
		}
		event.Title = fmt.Sprintf(event.Title, utility.EscapeMarkdown(name))
		event.Links = []utility.EventLink{{Label: "Profile", URL: utility.SiteURL + "/stats/" + id}, leaderboardsLink}
		utility.ReportEvent(event)
	}
	// Even when nothing changed: an earlier call may have failed halfway.
	return reconcileMembers(ctx, `m.player_uuid = $1`, uuid)
}

// HiddenPlayers lists every hidden player, newest first.
func HiddenPlayers(ctx context.Context) ([]HiddenPlayer, error) {
	pool := postgres()
	if pool == nil {
		return nil, ErrUnavailable
	}
	rows, err := pool.Query(ctx, `SELECT h.uuid, coalesce(p.username, ''), h.reason, h.hidden_at
		FROM lb_hidden h LEFT JOIN players p USING (uuid) ORDER BY h.hidden_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []HiddenPlayer
	for rows.Next() {
		var uuid [16]byte
		var hidden HiddenPlayer
		if err := rows.Scan(&uuid, &hidden.Username, &hidden.Reason, &hidden.HiddenAt); err != nil {
			return nil, err
		}
		hidden.UUID = formatUUID(uuid)
		out = append(out, hidden)
	}
	return out, rows.Err()
}
