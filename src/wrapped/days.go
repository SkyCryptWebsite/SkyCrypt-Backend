package wrapped

import "time"

// firstDay is the first snapshot there is.
var firstDay = time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)

// DaysFor returns the snapshot days a fetch can describe: the last one, if there was one, and the next. Snapshots are
// of the 1st of every month as it starts, UTC, so January's also serves the yearly Wrapped. Nothing has to run on the
// day itself.
func DaysFor(at time.Time) []time.Time {
	at = at.UTC()
	if at.Before(firstDay) {
		return []time.Time{firstDay}
	}
	last := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	return []time.Time{last, last.AddDate(0, 1, 0)}
}
