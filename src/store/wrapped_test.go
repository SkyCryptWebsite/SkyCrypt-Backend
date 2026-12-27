package store

import (
	"context"
	"os"
	"testing"
	"time"

	"skycrypt/src/constants"
	"skycrypt/src/wrapped"

	"github.com/jackc/pgx/v5/pgxpool"
)

const wrappedMember = `{
	"leveling":{"experience":5000,"completions":{"NUCLEUS_RUNS":50}},
	"player_data":{"experience":{"SKILL_MINING":100.4,"SKILL_DUNGEONEERING":9}},
	"collection":{"WHEAT":70,"ENCHANTED_COAL":5},
	"slayer":{"slayer_bosses":{"zombie":{"xp":300}}},
	"dungeons":{"secrets":12,"dungeon_types":{"catacombs":{"experience":80,"tier_completions":{"7":3,"total":3},"fastest_time":{"7":1}}}},
	"player_stats":{"kills":{"total":10,"zombie":4,"pest_rat":2},"deaths":{"total":6},
		"auctions":{"gold_earned":1000,"gold_spent":"odd"},"mythos":{"kills":8}},
	"bestiary":{"kills":{"zombie_1":900,"pest_rat_1":5},"deaths":{"zombie_1":2}},
	"mining_core":{"powder_mithril":55,"powder_spent_mithril":5,"powder_mithril_total":-1,"powder_gemstone":10,"powder_spent_gemstone":30,"crystals":{"jade_crystal":{"total_placed":60},"amber_crystal":{"total_placed":61},
		"amethyst_crystal":{"total_placed":60},"sapphire_crystal":{"total_placed":60},"topaz_crystal":{"total_placed":60}}},
	"foraging":{"tree_gifts":{"FIG":4,"milestone_tier_claimed":{"FIG":2}}},
	"jacobs_contest":{"contests":{"a":{},"b":{"collected":1}}}
}`

func TestWrappedReadsEveryPart(t *testing.T) {
	var light profileLight
	object := []byte(`{"members":{"` + alice + `":` + wrappedMember + `}}`)
	if err := profileDecoder.Unmarshal(object, &light); err != nil {
		t.Fatal(err)
	}
	write, err := lightProfile([16]byte{}, light, object)
	if err != nil {
		t.Fatal(err)
	}
	record := memberParts(write.members[0].values, write.members[0].hidden, time.Now())
	var activity activityJSON
	if err := profileDecoder.Unmarshal([]byte(wrappedMember), &activity); err != nil {
		t.Fatal(err)
	}
	record.Set(wrapped.PartActivity, time.Now(), activity.values())

	want := map[wrapped.Part]map[string]int64{
		wrapped.PartProgress: {"skyblock_level": 5000, "slayer:zombie": 300, "dungeons:catacombs": 80, "dungeons:catacombs:7:completions": 3,
			"kills:total": 10, "deaths:total": 6, "pests:rat": 5},
		wrapped.PartSkills:      {"skill:mining": 100},
		wrapped.PartCollections: {"collection:WHEAT": 70},
		wrapped.PartActivity: {"dungeons:secrets": 12, "auctions:earned": 1000, "mythological:kills": 8, "powder:mithril": 55, "powder:gemstone": 40,
			"mining:nucleus_runs": 60, "tree_gifts:fig": 4, "farming:contests": 2},
	}
	for part, values := range want {
		got := record[part].Values
		if len(got) != len(values) {
			t.Errorf("part %d is %v, want %v", part, got, values)
		}
		for key, value := range values {
			if got[key] != value {
				t.Errorf("%s = %d, want %d", key, got[key], value)
			}
		}
	}

	hidden := memberParts(map[string]int64{"skyblock_level": 1}, map[string]bool{hiddenSkills: true, hiddenCollections: true}, time.Now())
	if len(hidden) != 1 {
		t.Errorf("hidden categories were stored: %v", hidden)
	}
}

func TestMuseumXPCountsLowerTiersOnce(t *testing.T) {
	museum := constants.MuseumConstants{
		DonationXP: map[string]int{"END": 4, "VOID": 6, "ARMOR": 10, "AXE": 3},
		Children:   map[string]string{"VOID": "END"},
		Aliases:    map[string]string{"STARRED_AXE": "AXE"},
	}
	if got := museum.DonatedXP([]string{"END", "VOID", "ARMOR", "STARRED_AXE", "GONE"}); got != 23 {
		t.Errorf("got %d, want 23", got)
	}
}

// These need SKYCRYPT_TEST_DATABASE_URL and SKYCRYPT_TEST_WRAPPED_DATABASE_URL, both wiped.
func testWrapped(t *testing.T) context.Context {
	t.Helper()
	ctx := testDatabase(t)
	url := os.Getenv("SKYCRYPT_TEST_WRAPPED_DATABASE_URL")
	if url == "" {
		t.Skip("SKYCRYPT_TEST_WRAPPED_DATABASE_URL is not set")
	}
	pool, err := wrapped.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if pool, err = wrapped.Open(ctx, url); err != nil {
		t.Fatal(err)
	}
	wrapped.Use(pool)
	t.Cleanup(func() { wrapped.Use(nil); pool.Close() })
	return ctx
}

func wrappedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := wrapped.Open(context.Background(), os.Getenv("SKYCRYPT_TEST_WRAPPED_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func day(month time.Month) time.Time { return time.Date(2027, month, 1, 0, 0, 0, 0, time.UTC) }

func loadWrapped(t *testing.T, ctx context.Context, profile, player string, on time.Time) wrapped.Record {
	t.Helper()
	records, err := wrapped.Load(ctx, mustUUID(t, profile), on)
	if err != nil {
		t.Fatal(err)
	}
	return records[mustUUID(t, player)]
}

func level(xp int) string { return `{"leveling":{"experience":` + itoa(xp) + `}}` }

func TestIngestTakesMonthlySnapshots(t *testing.T) {
	ctx := testWrapped(t)
	store := func(at time.Time, profile, mode string, members map[string]string) {
		t.Helper()
		body := `{"success":true,"profiles":[` + profileJSON(profile, "Apple", mode, true, members) + `]}`
		if err := storeProfiles(ctx, alice, []byte(body), at); err != nil {
			t.Fatal(err)
		}
	}
	store(day(1).Add(-48*time.Hour), coop, "", map[string]string{alice: level(100)})
	store(day(1).Add(-time.Minute), coop, "", map[string]string{alice: level(200)})
	store(day(1).Add(time.Hour), coop, "", map[string]string{alice: level(300), bob: wrappedMember})
	store(day(2).Add(-time.Hour), coop, "", map[string]string{alice: wrappedMember, bob: level(5100)})
	store(day(2).Add(2*time.Hour), solo, "bingo", map[string]string{alice: level(5)})

	for _, want := range []struct {
		player string
		on     time.Time
		level  int64
	}{{alice, day(1), 200}, {bob, day(1), 5000}, {alice, day(2), 5000}, {bob, day(2), 5100}, {bob, day(6), 5100}} {
		got := loadWrapped(t, ctx, coop, want.player, want.on)[wrapped.PartProgress].Values["skyblock_level"]
		if got != want.level {
			t.Errorf("%s has level %d on %s, want %d", want.player[:1], got, want.on.Format(time.DateOnly), want.level)
		}
	}
	// Bob hid their collections after January: February keeps them, with the time they were last seen.
	if got := loadWrapped(t, ctx, coop, bob, day(2))[wrapped.PartCollections]; got.Values["collection:WHEAT"] != 70 || !got.At.Equal(day(1).Add(time.Hour)) {
		t.Errorf("hidden collections became %v", got)
	}
	if got := loadWrapped(t, ctx, solo, alice, day(3)); got != nil {
		t.Errorf("a bingo profile was stored: %v", got)
	}
}

func TestCopyIntoWrapped(t *testing.T) {
	ctx := testWrapped(t)
	// Stored before Wrapped existed.
	pool := wrappedPool(t)
	wrapped.Use(nil)
	at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{alice: wrappedMember}) + `,` +
		profileJSON(solo, "Kiwi", "", false, map[string]string{alice: wrappedMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), at); err != nil {
		t.Fatal(err)
	}
	wrapped.Use(pool)
	// The solo profile's body was evicted: only its leaderboard values are left.
	if _, err := postgres().Exec(ctx, `DELETE FROM blobs WHERE profile_id = $1`, mustUUID(t, solo)); err != nil {
		t.Fatal(err)
	}
	// The first copy stored the wrong powder.
	wrong := wrapped.Record{}
	wrong.Set(wrapped.PartActivity, at, map[string]int64{"powder:mithril": 1})
	if err := wrapped.Save(ctx, mustUUID(t, coop), 0, map[[16]byte]wrapped.Record{mustUUID(t, alice): wrong}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := copyIntoWrapped(ctx); err != nil {
			t.Fatal(err)
		}
	}
	full, evicted := loadWrapped(t, ctx, coop, alice, day(1)), loadWrapped(t, ctx, solo, alice, day(1))
	if full[wrapped.PartActivity].Values["dungeons:secrets"] != 12 || !full[wrapped.PartProgress].At.Equal(at) {
		t.Errorf("the stored profile was not copied: %v", full)
	}
	if got := full[wrapped.PartActivity].Values["powder:mithril"]; got != 55 {
		t.Errorf("the copy left the wrong powder: %d, want 55", got)
	}
	if evicted[wrapped.PartProgress].Values["skyblock_level"] != 5000 || evicted[wrapped.PartCollections].Values["collection:WHEAT"] != 70 {
		t.Errorf("the leaderboard values were not copied: %v", evicted)
	}
	if _, ok := evicted[wrapped.PartActivity]; ok {
		t.Error("activity the leaderboards don't have was stored as 0")
	}
}
