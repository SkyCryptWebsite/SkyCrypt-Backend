package wrapped

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A player's history is one row per snapshot day, each holding only the parts and values that differ from the row
// before. The values themselves are whole, not differences, so a row that got lost would only take its own changes
// with it. Reading a day means laying the rows up to it over each other.
type history map[time.Time]storedRow

type storedRow struct {
	mode int16
	data []byte
}

// overlay returns base with the changes of a row applied.
func overlay(base, changes Record) Record {
	out := maps.Clone(base)
	if out == nil {
		out = Record{}
	}
	for part, section := range changes {
		values := maps.Clone(out[part].Values)
		if values == nil {
			values = make(map[string]int64, len(section.Values))
		}
		for key, value := range section.Values {
			if value == 0 {
				delete(values, key)
			} else {
				values[key] = value
			}
		}
		out[part] = Section{At: section.At, Values: values}
	}
	return out
}

// changesFrom returns what overlay needs to get from base to now. A part that was only seen again, unchanged, has no
// values, just its new time; a value that is gone is a 0.
func changesFrom(base, now Record) Record {
	out := Record{}
	for part, section := range now {
		old, ok := base[part]
		if ok && old.At.Equal(section.At) && maps.Equal(old.Values, section.Values) {
			continue
		}
		values := map[string]int64{}
		for key, value := range section.Values {
			if old.Values[key] != value {
				values[key] = value
			}
		}
		for key := range old.Values {
			if _, ok := section.Values[key]; !ok {
				values[key] = 0
			}
		}
		out[part] = Section{At: section.At, Values: values}
	}
	return out
}

// confirmAfter limits how often a part whose values didn't change is rewritten only to move its time forward.
const confirmAfter = 24 * time.Hour

// describesBetter reports whether a says more about how things were on day than b: the one closer to it does.
// The same fetch read again replaces what an older version of the code made of it.
func describesBetter(day time.Time, a, b Section) bool {
	if a.At.Equal(b.At) {
		return !maps.Equal(a.Values, b.Values)
	}
	if a.At.Before(day) && a.At.After(b.At) && a.At.Sub(b.At) < confirmAfter && maps.Equal(a.Values, b.Values) {
		return false
	}
	return a.At.Sub(day).Abs() < b.At.Sub(day).Abs()
}

// add works a freshly fetched record into the history and returns the rows that have to be written. Until a snapshot
// day comes, its row follows every fetch. After it, only a fetch closer to the day than the last one before it still
// counts, so a player who is looked up a day after it isn't stuck with what they had weeks earlier. From then on the
// day is final. The order in which records are added doesn't matter.
func (h history) add(fresh Record, mode int16) (history, error) {
	var first, last time.Time
	for _, section := range fresh {
		days := DaysFor(section.At)
		if first.IsZero() || days[0].Before(first) {
			first = days[0]
		}
		if end := days[len(days)-1]; end.After(last) {
			last = end
		}
	}
	if first.IsZero() {
		return nil, nil
	}
	// A month without a row shows the one before it. If that one changes now, which a fetch that arrives late can do,
	// the month needs a row of its own to stay as it is, so look at every month up to the last that can be affected.
	days := slices.Collect(maps.Keys(h))
	for _, day := range days {
		if after := day.AddDate(0, 1, 0); after.After(last) {
			last = after
		}
	}
	for day := first; !day.After(last); day = day.AddDate(0, 1, 0) {
		if !slices.ContainsFunc(days, day.Equal) {
			days = append(days, day)
		}
	}
	slices.SortFunc(days, time.Time.Compare)

	out := history{}
	var oldState, newState Record
	for _, day := range days {
		row, exists := h[day]
		if exists {
			changes, err := decode(row.data)
			if err != nil {
				return nil, err
			}
			oldState = overlay(oldState, changes)
		} else {
			row.mode = mode
		}

		state := maps.Clone(oldState)
		if state == nil {
			state = Record{}
		}
		if !day.Before(first) {
			for part, section := range fresh {
				if DaysFor(section.At)[0].After(day) {
					// Fetched too late to describe this day.
					continue
				}
				if current, ok := state[part]; !ok || describesBetter(day, section, current) {
					state[part] = section
					row.mode = mode
				}
			}
		}

		changes := changesFrom(newState, state)
		newState = state
		if !exists && len(changes) == 0 {
			continue
		}
		if data := encode(changes); !exists || !bytes.Equal(data, row.data) {
			out[day] = storedRow{mode: row.mode, data: data}
		}
	}
	return out, nil
}

// at returns the state on a snapshot day, nil when the player wasn't known yet.
func (h history) at(day time.Time) (Record, error) {
	var state Record
	days := slices.SortedFunc(maps.Keys(h), time.Time.Compare)
	for _, d := range days {
		if d.After(day) {
			break
		}
		changes, err := decode(h[d].data)
		if err != nil {
			return nil, err
		}
		state = overlay(state, changes)
	}
	return state, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readHistories(ctx context.Context, db querier, profile [16]byte) (map[[16]byte]history, error) {
	rows, err := db.Query(ctx, `SELECT player_uuid, day, game_mode, data FROM snapshots WHERE profile_id = $1`, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[[16]byte]history{}
	for rows.Next() {
		var player [16]byte
		var day time.Time
		var row storedRow
		if err := rows.Scan(&player, &day, &row.mode, &row.data); err != nil {
			return nil, err
		}
		if out[player] == nil {
			out[player] = history{}
		}
		out[player][day.UTC()] = row
	}
	return out, rows.Err()
}

// Load returns every known member's stats on a snapshot day, by player. Each part says when it was seen.
func Load(ctx context.Context, profile [16]byte, day time.Time) (map[[16]byte]Record, error) {
	pool, err := current()
	if err != nil {
		return nil, err
	}
	histories, err := readHistories(ctx, pool, profile)
	if err != nil {
		return nil, err
	}
	out := map[[16]byte]Record{}
	for player, h := range histories {
		record, err := h.at(day)
		if err != nil {
			return nil, fmt.Errorf("player %x: %w", player, err)
		}
		if record != nil {
			out[player] = record
		}
	}
	return out, nil
}

// Save works what was just fetched about a profile's members into their snapshots.
func Save(ctx context.Context, profile [16]byte, mode int16, members map[[16]byte]Record) error {
	pool, err := current()
	if err != nil {
		return err
	}
	// Often nothing changed since the last fetch: look before locking.
	writes, err := pendingWrites(ctx, pool, profile, mode, members)
	if err != nil || writes.Len() == 0 {
		return err
	}
	return write(ctx, pool, profile, mode, members)
}

// write reads the rows again under a lock on the profile, so two writers can't base their rows on the same old one.
func write(ctx context.Context, pool *pgxpool.Pool, profile [16]byte, mode int16, members map[[16]byte]Record) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Distinct profiles may share a key; that only makes them wait for each other.
		key := int32(binary.BigEndian.Uint32(profile[:4]) ^ binary.BigEndian.Uint32(profile[12:]))
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, profileLockSpace, key); err != nil {
			return err
		}
		writes, err := pendingWrites(ctx, tx, profile, mode, members)
		if err != nil || writes.Len() == 0 {
			return err
		}
		return tx.SendBatch(ctx, writes).Close()
	})
}

func pendingWrites(ctx context.Context, db querier, profile [16]byte, mode int16, members map[[16]byte]Record) (*pgx.Batch, error) {
	histories, err := readHistories(ctx, db, profile)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	for player, record := range members {
		rows, err := histories[player].add(record, mode)
		if err != nil {
			return nil, fmt.Errorf("player %x: %w", player, err)
		}
		for day, row := range rows {
			batch.Queue(`INSERT INTO snapshots (profile_id, player_uuid, day, game_mode, data) VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (profile_id, player_uuid, day) DO UPDATE SET game_mode = excluded.game_mode, data = excluded.data`,
				profile, player, day, row.mode, row.data)
		}
	}
	return batch, nil
}
