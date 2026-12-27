package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"skycrypt/src/db"
)

// testRedis connects to SKYCRYPT_TEST_REDIS_ADDR, a disposable Redis that is flushed before each run.
func testRedis(t *testing.T, ctx context.Context) {
	t.Helper()
	addr := os.Getenv("SKYCRYPT_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("SKYCRYPT_TEST_REDIS_ADDR is not set")
	}
	if _, err := db.Redis(); err != nil {
		if err := db.InitRedis(addr, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	client, _ := db.Redis()
	if err := client.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if err := loadScripts(ctx, client); err != nil {
		t.Fatal(err)
	}
	thresholds.Clear()
	statKeyCache.Lock()
	statKeyCache.byKey, statKeyCache.byID = map[string]int32{}, map[int32]string{}
	statKeyCache.Unlock()
}

func board(t *testing.T, ctx context.Context, key, mode string) []Entry {
	t.Helper()
	page, err := LeaderboardPage(ctx, key, mode, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return page.Entries
}

func rankedUUIDs(entries []Entry) []string {
	var out []string
	for _, entry := range entries {
		out = append(out, entry.UUID)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

const bigMember = `{"leveling":{"experience":30000},
	"player_data":{"experience":{"SKILL_FARMING":5000,"SKILL_DUNGEONEERING":10,"SKILL_FORAGING_extra_level_cap":3}},
	"slayer":{"slayer_bosses":{"zombie":{"xp":2000},"wolf":{"xp":1000},"vampire":{}}},
	"dungeons":{"dungeon_types":{"catacombs":{"experience":900,"tier_completions":{"7":4,"total":4},
		"fastest_time_s_plus":{"7":250000,"best":250000}}}},
	"nether_island_player_data":{"kuudra_completed_tiers":{"infernal":10,"hot":2,"highest_wave_hot":5}},
	"player_stats":{"kills":{"total":9000,"zombie":9000,"pest_mite":2},"deaths":{"total":9,"void":9}},
	"bestiary":{"kills":{"zombie_1":20,"zombie_7":30,"pest_mite_1":7,"last_killed_mob":"zombie_7"},"deaths":{"zombie_1":3}},
	"collection":{"WHEAT":100},
	"inventory":{}}`

const smallMember = `{"leveling":{"experience":10000},
	"player_data":{"experience":{"SKILL_FARMING":9000}},
	"dungeons":{"dungeon_types":{"catacombs":{"experience":100,"fastest_time_s_plus":{"7":200000}}}},
	"bestiary":{"kills":{"zombie_1":80}},
	"collection":{"WHEAT":50},
	"inventory":{}}`

func TestLeaderboardsRankEveryStat(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	now := time.Now()

	body := `{"success":true,"profiles":[` +
		profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember, bob: smallMember}) + `,` +
		profileJSON(ironman, "Banana", "ironman", false, map[string]string{alice: `{"leveling":{"experience":20000},"inventory":{}}`}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), now); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]string{
		"skyblock_level":                         {alice, alice, bob},
		"skill:farming":                          {bob, alice},
		"slayer:total":                           {alice},
		"slayer:zombie":                          {alice},
		"dungeons:catacombs":                     {alice, bob},
		"dungeons:catacombs:7:completions":       {alice},
		"dungeons:catacombs:total:completions":   {alice},
		"dungeons:catacombs:7:fastest_s_plus":    {bob, alice}, // lower time ranks higher
		"kuudra:infernal":                        {alice},
		"kuudra:total":                           {alice},
		"bestiary:kills:zombie":                  {bob, alice},
		"bestiary:kills:total":                   {bob, alice},
		"bestiary:deaths:zombie":                 {alice},
		"pests:mite":                             {alice},
		"collection:WHEAT":                       {alice, bob},
		"skill:dungeoneering":                    nil,
		"bestiary:kills:pest_mite":               nil,
		"bestiary:deaths:void":                   nil,
		"kills:total":                            nil,
		"kuudra:highest_wave_hot":                nil,
		"slayer:vampire":                         nil,
		"dungeons:catacombs:best:fastest_s_plus": nil,
	}
	for key, want := range cases {
		if got := rankedUUIDs(board(t, ctx, key, "all")); !equal(got, want) {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}

	if entries := board(t, ctx, "dungeons:catacombs:7:fastest_s_plus", "all"); entries[0].Raw != 200000 {
		t.Errorf("fastest time raw = %d, want 200000", entries[0].Raw)
	}

	// The coop board sums every member's collection.
	coopBoard := board(t, ctx, "coop_collection:WHEAT", "all")
	if len(coopBoard) != 1 || !coopBoard[0].Profile || coopBoard[0].Raw != 150 || len(coopBoard[0].Members) != 2 {
		t.Fatalf("coop board = %+v", coopBoard)
	}
	if got := rankedUUIDs(board(t, ctx, "skyblock_level", "ironman")); !equal(got, []string{alice}) {
		t.Errorf("ironman board = %v", got)
	}

	ranks, err := PlayerRanks(ctx, alice)
	if err != nil || len(ranks) != 2 {
		t.Fatalf("player ranks: %+v %v", ranks, err)
	}
	foundCoop := false
	for _, r := range ranks[0].Ranks {
		if r.Key == "coop_collection:WHEAT" && r.Rank == 1 {
			foundCoop = true
		}
	}
	if !foundCoop {
		t.Errorf("alice's ranks miss the coop collection: %+v", ranks[0].Ranks)
	}

	// Alice hides her collections: the old value stays, marked older than the fetch.
	hiddenBody := `{"success":true,"profiles":[` +
		profileJSON(coop, "Apple", "", true, map[string]string{alice: `{"leveling":{"experience":31000},"inventory":{}}`, bob: smallMember}) + `,` +
		profileJSON(ironman, "Banana", "ironman", false, map[string]string{alice: `{"leveling":{"experience":20000},"inventory":{}}`}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(hiddenBody), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	wheat := board(t, ctx, "collection:WHEAT", "all")
	if len(wheat) != 2 || wheat[0].UUID != alice || !wheat[0].UpdatedAt.Before(wheat[0].SeenAt) {
		t.Fatalf("hidden collection: %+v", wheat)
	}
	if got := rankedUUIDs(board(t, ctx, "bestiary:kills:zombie", "all")); !equal(got, []string{bob}) {
		t.Errorf("kills aren't hideable, so alice's are gone with them: %v", got)
	}

	// Alice deletes her ironman profile.
	left := `{"success":true,"profiles":[` +
		profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember, bob: smallMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(left), now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := board(t, ctx, "skyblock_level", "ironman"); len(got) != 0 {
		t.Errorf("deleted ironman profile still ranked: %v", rankedUUIDs(got))
	}

	// After a Redis restart the boards come back from Postgres.
	client, _ := db.Redis()
	_ = client.FlushDB(ctx).Err()
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	page, _ := LeaderboardPage(ctx, "skill:farming", "all", 0, 10)
	if !page.Ready || !equal(rankedUUIDs(page.Entries), []string{bob, alice}) {
		t.Fatalf("rebuilt: ready=%v %v", page.Ready, rankedUUIDs(page.Entries))
	}
}

func TestLeaderboardsKeepOnlyTheTop(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	t.Setenv("LEADERBOARD_SIZE", "2")

	carol := "33333333333333333333333333333333"
	members := map[string]string{
		alice: `{"leveling":{"experience":100}}`,
		bob:   `{"leveling":{"experience":300}}`,
		carol: `{"leveling":{"experience":200}}`,
	}
	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, members) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rankedUUIDs(board(t, ctx, "skyblock_level", "all")); !equal(got, []string{bob, carol}) {
		t.Fatalf("capped board = %v, want bob and carol", got)
	}
	for player, want := range map[string]int64{alice: 0, bob: 1, carol: 2} {
		profiles, err := PlayerRanks(ctx, player)
		if err != nil || len(profiles) != 1 {
			t.Fatalf("ranks = %v, %v", profiles, err)
		}
		var got int64
		for _, rank := range profiles[0].Ranks {
			if rank.Key == "skyblock_level" {
				got = rank.Rank
			}
		}
		if got != want {
			t.Errorf("rank %d, want %d (0 is off the board)", got, want)
		}
	}

	// A rebuild at another size refills from Postgres.
	t.Setenv("LEADERBOARD_SIZE", "3")
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rankedUUIDs(board(t, ctx, "skyblock_level", "all")); !equal(got, []string{bob, carol, alice}) {
		t.Fatalf("rebuilt board = %v", got)
	}
}

// A rebuild reads the stored records on its own, and must end up with the boards ingest filled one by one.
func TestRebuildMatchesIngest(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	client, _ := db.Redis()
	body := `{"success":true,"profiles":[` +
		profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember, bob: smallMember}) + `,` +
		profileJSON(ironman, "Banana", "ironman", false, map[string]string{alice: bigMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}
	// A damaged record is left out rather than stopping the rebuild.
	if _, err := postgres().Exec(ctx, `UPDATE member_values SET data = '\x000001ffffffff0f02' WHERE member_id =
		(SELECT id FROM profile_members WHERE player_uuid = $1)`, mustUUID(t, bob)); err != nil {
		t.Fatal(err)
	}
	var damaged int64
	if err := postgres().QueryRow(ctx, `SELECT id FROM profile_members WHERE player_uuid = $1`, mustUUID(t, bob)).Scan(&damaged); err != nil {
		t.Fatal(err)
	}

	boards := func() map[string]string {
		names, err := client.SMembers(ctx, boardsKey).Result()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, name := range names {
			if entries := client.ZRangeWithScores(ctx, name, 0, -1).Val(); len(entries) > 0 {
				out[name] = fmt.Sprint(entries)
			}
		}
		return out
	}
	for name := range boards() {
		client.ZRem(ctx, name, memberEntity(damaged))
	}
	before := boards()
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	after := boards()
	if len(before) < 50 || len(after) != len(before) {
		t.Errorf("%d boards became %d", len(before), len(after))
	}
	for name, want := range before {
		if after[name] != want {
			t.Errorf("%s = %s, want %s", name, after[name], want)
		}
	}
}

// Redis can evict a single board, which then starts again with only the players whose value changes.
func TestLostBoardsAreFoundAndRebuilt(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	client, _ := db.Redis()
	now := time.Now()
	store := func(at time.Time, a, b string) {
		t.Helper()
		body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{alice: a, bob: b}) + `]}`
		if err := storeProfiles(ctx, alice, []byte(body), at); err != nil {
			t.Fatal(err)
		}
	}
	member := func(wheat string) string { return `{"collection":{"WHEAT":` + wheat + `},"inventory":{}}` }
	lost := func() []string {
		t.Helper()
		boards, err := lostBoards(ctx, client)
		if err != nil {
			t.Fatal(err)
		}
		return boards
	}
	store(now, member("100"), member("50"))
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	if got := lost(); len(got) != 0 {
		t.Fatalf("lost %v after a rebuild", got)
	}

	wheat := boardKey("collection:WHEAT", "all")
	client.Del(ctx, wheat)
	store(now.Add(time.Minute), member("100"), member("60"))
	if got := rankedUUIDs(board(t, ctx, "collection:WHEAT", "all")); !equal(got, []string{bob}) {
		t.Fatalf("the board has %v, the test expects only the player who changed", got)
	}
	if got := lost(); !equal(got, []string{wheat}) {
		t.Errorf("lost %v, want the board that was started again", got)
	}
	if page, err := LeaderboardPage(ctx, "collection:WHEAT", "all", 0, 10); err != nil || page.Ready {
		t.Errorf("a lost board says it is complete (%v)", err)
	}
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rankedUUIDs(board(t, ctx, "collection:WHEAT", "all")); !equal(got, []string{alice, bob}) {
		t.Errorf("after the rebuild the board has %v", got)
	}
	if page, err := LeaderboardPage(ctx, "collection:WHEAT", "all", 0, 10); err != nil || !page.Ready {
		t.Errorf("the rebuilt board isn't ready (%v)", err)
	}

	client.Del(ctx, wheat)
	if got := lost(); !equal(got, []string{wheat}) {
		t.Errorf("lost %v, want the board nobody wrote to since", got)
	}
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}

	// Boards that are empty because everyone left them aren't lost.
	if _, err := postgres().Exec(ctx, `UPDATE profile_members SET removed_at = now()`); err != nil {
		t.Fatal(err)
	}
	if err := reconcileMembers(ctx, `true`); err != nil {
		t.Fatal(err)
	}
	for _, name := range lost() {
		if name == wheat {
			t.Error("a board everybody left counts as lost")
		}
	}
}

func TestLeaderboardsShareRanks(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)

	carol := "33333333333333333333333333333333"
	dave := "44444444444444444444444444444444"
	// Dungeon times rank lower first, so the tie is on a negated score.
	member := func(xp, time int) string {
		return fmt.Sprintf(`{"leveling":{"experience":%d},
			"dungeons":{"dungeon_types":{"catacombs":{"experience":100,"fastest_time_s_plus":{"7":%d}}}}}`, xp, time)
	}
	members := map[string]string{
		alice: member(300, 200000),
		bob:   member(300, 200000),
		carol: member(300, 100000),
		dave:  member(100, 300000),
	}
	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, members) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}

	ranks := func(key string, offset, limit int64) []int64 {
		t.Helper()
		page, err := LeaderboardPage(ctx, key, "all", offset, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, entry := range page.Entries {
			out = append(out, entry.Rank)
		}
		return out
	}
	for _, c := range []struct {
		key           string
		offset, limit int64
		want          []int64
	}{
		{"skyblock_level", 0, 10, []int64{1, 1, 1, 4}},
		{"skyblock_level", 1, 1, []int64{1}}, // tied with the page before
		{"skyblock_level", 2, 2, []int64{1, 4}},
		{"skyblock_level", 3, 1, []int64{4}},
		{"dungeons:catacombs:7:fastest_s_plus", 0, 10, []int64{1, 2, 2, 4}},
		{"dungeons:catacombs:7:fastest_s_plus", 2, 2, []int64{2, 4}},
	} {
		if got := ranks(c.key, c.offset, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("%s from %d = %v, want %v", c.key, c.offset, got, c.want)
		}
	}

	// A player's ranks match the board, while their position still says which page they are on.
	positions := map[int64]bool{}
	for _, uuid := range []string{alice, bob, carol} {
		profiles, err := PlayerRanks(ctx, uuid)
		if err != nil || len(profiles) != 1 {
			t.Fatalf("player ranks: %+v %v", profiles, err)
		}
		for _, r := range profiles[0].Ranks {
			if r.Key == "skyblock_level" {
				if r.Rank != 1 || r.ModeRank != 1 {
					t.Errorf("%s: rank %d, mode rank %d, want 1 and 1", uuid, r.Rank, r.ModeRank)
				}
				positions[r.Position] = true
			}
		}
	}
	if len(positions) != 3 || !positions[1] || !positions[2] || !positions[3] {
		t.Errorf("positions = %v, want 1, 2 and 3", positions)
	}
}

func TestGardenAndBackfill(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	now := time.Now()

	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), now); err != nil {
		t.Fatal(err)
	}
	garden := []byte(`{"success":true,"garden":{"garden_experience":5000,"resources_collected":{"WHEAT":123,"MELON":0}}}`)
	if err := storeBlob(ctx, coop, kindGarden, garden, now); err != nil {
		t.Fatal(err)
	}
	if err := updateGardenValues(ctx, mustUUID(t, coop), garden, now); err != nil {
		t.Fatal(err)
	}
	if got := board(t, ctx, "garden:milestone:WHEAT", "all"); len(got) != 1 || got[0].Raw != 123 || !got[0].Profile {
		t.Fatalf("garden milestone board = %+v", got)
	}
	if got := board(t, ctx, "garden:milestone:MELON", "all"); len(got) != 0 {
		t.Fatalf("zero milestone ranked: %+v", got)
	}
	// The garden must not wipe the coop collections it shares the record with.
	if got := board(t, ctx, "coop_collection:WHEAT", "all"); len(got) != 1 {
		t.Fatalf("coop collection lost after garden update: %+v", got)
	}

	// Records written by an older set of stats get recomputed from the stored profile.
	if _, err := db.Postgres().Exec(ctx, `UPDATE member_values SET version = 1, data = ''`); err != nil {
		t.Fatal(err)
	}
	if done, err := backfillStats(ctx); err != nil || done != 1 {
		t.Fatalf("backfilled %d profiles, err %v", done, err)
	}
	if got := board(t, ctx, "bestiary:kills:zombie", "all"); len(got) != 1 || got[0].Raw != 50 {
		t.Fatalf("after backfill: %+v", got)
	}
	if done, _ := backfillStats(ctx); done != 0 {
		t.Fatalf("a second backfill did %d profiles", done)
	}
}

// Reading a record may need stat_keys. Done while the page's own rows were open, 8 pages at once each held one of the
// pool's 8 connections and waited for a second one forever.
func TestLeaderboardReadsDoNotExhaustThePool(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember, bob: smallMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}

	for _, read := range []struct {
		name string
		run  func(ctx context.Context) error
	}{
		{"page", func(ctx context.Context) error {
			_, err := LeaderboardPage(ctx, "skill:farming", "all", 0, 100)
			return err
		}},
		{"ranks", func(ctx context.Context) error {
			_, err := PlayerRanks(ctx, alice)
			return err
		}},
	} {
		for range 3 {
			statKeyCache.Lock()
			clear(statKeyCache.byKey)
			clear(statKeyCache.byID)
			statKeyCache.Unlock()

			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			errs := make(chan error, 40)
			for range cap(errs) {
				go func() { errs <- read.run(ctx) }()
			}
			for range cap(errs) {
				if err := <-errs; err != nil {
					t.Errorf("%s: %v", read.name, err)
				}
			}
			cancel()
		}
	}
}

func TestCoopTotalsKeepFormerMembers(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)

	member := func(wheat, social int, rest string) string {
		return fmt.Sprintf(`{"collection":{"WHEAT":%d},"player_data":{"experience":{"SKILL_SOCIAL":%d}},"inventory":{}%s}`, wheat, social, rest)
	}
	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{
		alice: member(100, 30, ""),
		bob:   member(50, 20, `,"profile":{"deletion_notice":{"timestamp":1}}`),
	}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int64{"coop_collection:WHEAT": 150, "coop_skill:social": 50, "skill:social": 30} {
		if got := board(t, ctx, key, "all"); len(got) != 1 || got[0].Raw != want {
			t.Errorf("%s = %+v, want %d", key, got, want)
		}
	}
}

// Beta and production share one Redis: a rebuild by one version must not make the other's due.
func TestReadyKeyIsPerVersion(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	client, _ := db.Redis()
	if err := client.Set(ctx, "lb:ready", "1000:3", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := rebuildBoards(ctx); err != nil {
		t.Fatal(err)
	}
	if got := client.Get(ctx, "lb:ready").Val(); got != "1000:3" {
		t.Errorf("the other version's key is now %q", got)
	}
	if page, err := LeaderboardPage(ctx, "skyblock_level", "all", 0, 1); err != nil || !page.Ready {
		t.Errorf("page = %+v %v, want it ready", page, err)
	}
}
