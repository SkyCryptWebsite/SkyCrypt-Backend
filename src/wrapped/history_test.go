package wrapped

import (
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func wheat(at time.Time, n int64) Record {
	r := Record{}
	r.Set(PartCollections, at, map[string]int64{"collection:WHEAT": n, "collection:COAL": 5})
	return r
}

func wheatOf(r Record) int64 { return r[PartCollections].Values["collection:WHEAT"] }

func mustAdd(t *testing.T, h history, fresh Record) history {
	t.Helper()
	rows, err := h.add(fresh, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := history{}
	maps.Copy(out, h)
	maps.Copy(out, rows)
	return out
}

func TestDaysFor(t *testing.T) {
	date := func(year int, month time.Month) time.Time { return time.Date(year, month, 1, 0, 0, 0, 0, time.UTC) }
	for at, want := range map[string][]time.Time{
		"2026-10-05T00:00:00Z":      {date(2027, 1)},
		"2026-12-31T23:59:59Z":      {date(2027, 1)},
		"2027-01-01T00:00:00Z":      {date(2027, 1), date(2027, 2)},
		"2027-01-31T23:59:59Z":      {date(2027, 1), date(2027, 2)},
		"2027-12-31T20:00:00-05:00": {date(2028, 1), date(2028, 2)},
	} {
		parsed, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		if got := DaysFor(parsed); !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("%s: got %v, want %v", at, got, want)
		}
	}
}

// Whatever order fetches are stored in, a day must show the fetch closest to it of those that can describe it.
func TestEveryDayShowsTheClosestFetch(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		type fetch struct {
			at time.Time
			n  int64
		}
		fetches := make([]fetch, 1+random.IntN(12))
		for i := range fetches {
			fetches[i] = fetch{firstDay.Add(time.Duration(random.IntN(200*24*3600)-20*24*3600) * time.Second), int64(i + 1)}
		}
		h := history{}
		for _, f := range fetches {
			h = mustAdd(t, h, wheat(f.at, f.n))
		}
		if len(h) > 8 {
			t.Fatalf("%d rows for at most 8 months", len(h))
		}
		for month := range 8 {
			day := firstDay.AddDate(0, month, 0)
			var best *fetch
			for _, f := range fetches {
				if !DaysFor(f.at)[0].After(day) && (best == nil || f.at.Sub(day).Abs() < best.at.Sub(day).Abs()) {
					best = &f
				}
			}
			state, err := h.at(day)
			if err != nil {
				t.Fatal(err)
			}
			if best == nil && state != nil {
				t.Fatalf("%v: got %d before the player was known", day, wheatOf(state))
			}
			if best != nil && (wheatOf(state) != best.n || state[PartCollections].Values["collection:COAL"] != 5) {
				t.Fatalf("%v: got %v, want %d from %v", day, state, best.n, best.at)
			}
		}
	}
}

func TestLaterRowsHoldOnlyChanges(t *testing.T) {
	h := mustAdd(t, nil, wheat(firstDay.Add(-time.Hour), 10))
	h = mustAdd(t, h, wheat(firstDay.AddDate(0, 0, 20), 30))
	if len(h) != 2 {
		t.Fatalf("%d rows, want one per month", len(h))
	}
	february := firstDay.AddDate(0, 1, 0)
	changes, err := decode(h[february].data)
	if err != nil || !maps.Equal(changes[PartCollections].Values, map[string]int64{"collection:WHEAT": 30}) {
		t.Errorf("February holds %v, %v, want only the changed value", changes, err)
	}

	// Spending everything is a change to 0, not a missing value.
	gone := Record{}
	gone.Set(PartCollections, firstDay.AddDate(0, 0, 25), map[string]int64{"collection:COAL": 5})
	state, err := mustAdd(t, h, gone).at(february)
	if _, ok := state[PartCollections].Values["collection:WHEAT"]; ok || err != nil {
		t.Errorf("a value that went to 0 is still there: %v, %v", state, err)
	}

	// Seen again without changes: nothing within a day, only the new time after it.
	if rows, _ := h.add(wheat(firstDay.AddDate(0, 0, 20).Add(time.Hour), 30), 0); len(rows) != 0 {
		t.Errorf("an unchanged fetch wrote %d rows", len(rows))
	}
	h = mustAdd(t, h, wheat(firstDay.AddDate(0, 0, 28), 30))
	if state, _ := h.at(february); !state[PartCollections].At.Equal(firstDay.AddDate(0, 0, 28)) || wheatOf(state) != 30 {
		t.Errorf("the time didn't move: %v", state)
	}
}
