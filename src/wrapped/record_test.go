package wrapped

import (
	"hash/fnv"
	"maps"
	"strings"
	"testing"
	"time"
)

func TestRecordRoundTrip(t *testing.T) {
	record := Record{}
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	record.Set(PartProgress, at, map[string]int64{"skyblock_level": 54321, "kills:total": 1 << 50, "deaths:total": 0})
	record.Set(PartCollections, at.Add(-time.Hour), map[string]int64{"collection:WHEAT": 7, "collection:ADDED_LATER": 9})
	record.Set(PartSkills, at, nil)

	got, err := decode(encode(record))
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(got, record, func(a, b Section) bool { return a.At.Equal(b.At) && maps.Equal(a.Values, b.Values) }) {
		t.Errorf("got %v, want %v", got, record)
	}
	if _, ok := got[PartNetworth]; ok {
		t.Error("a part that was never seen came back")
	}
	data := encode(record)
	for i := range data {
		if _, err := decode(data[:i]); err == nil && i < 2 {
			t.Errorf("a record cut to %d bytes decoded", i)
		}
	}
}

// Stored records hold only the position of a key, so changing the ones below would silently turn saved values into
// other stats. Add new keys after them and leave this test alone.
func TestKeysNeverMove(t *testing.T) {
	const count, sum = 181, 0x38bb0e12199d6215
	if len(keys) < count {
		t.Fatalf("%d keys, there were %d", len(keys), count)
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.Join(keys[:count], "\n")))
	if h.Sum64() != sum {
		t.Errorf("the first %d keys changed (sum %#x)", count, h.Sum64())
	}
	if len(keyIDs) != len(keys) {
		t.Error("a key is listed twice")
	}
}

func TestDatabaseURL(t *testing.T) {
	t.Setenv("WRAPPED_DATABASE_URL", "")
	for main, want := range map[string]string{
		"postgres://u:p@db:5432/skycrypt_backend?sslmode=disable": "postgres://u:p@db:5432/skycrypt_backend_wrapped?sslmode=disable",
		"host=db dbname=skycrypt_backend":                         "host=db dbname=skycrypt_backend dbname=skycrypt_backend_wrapped",
	} {
		t.Setenv("DATABASE_URL", main)
		if got, err := DatabaseURL(); err != nil || got != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
}
