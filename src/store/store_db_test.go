package store

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"skycrypt/src/db"
)

// These tests need a disposable Postgres: SKYCRYPT_TEST_DATABASE_URL is wiped before each run.
func testDatabase(t *testing.T) context.Context {
	t.Helper()
	url := os.Getenv("SKYCRYPT_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("SKYCRYPT_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()

	if db.Postgres() == nil {
		if err := db.InitPostgres(url); err != nil {
			t.Fatal(err)
		}
	}
	pool := db.Postgres()
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	// The new schema hands out stat ids again: ids an earlier test cached would name the wrong values.
	resetCaches()
	if err := migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	enabled.Store(true)
	return ctx
}

func profileJSON(id, cuteName, gameMode string, selected bool, members map[string]string) string {
	var b strings.Builder
	b.WriteString(`{"profile_id":"` + id + `","cute_name":"` + cuteName + `","selected":`)
	if selected {
		b.WriteString("true")
	} else {
		b.WriteString("false")
	}
	if gameMode != "" {
		b.WriteString(`,"game_mode":"` + gameMode + `"`)
	}
	b.WriteString(`,"members":{`)
	for i, uuid := range slices.Sorted(maps.Keys(members)) {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + uuid + `":` + members[uuid])
	}
	b.WriteString(`}}`)
	return b.String()
}

const (
	alice   = "11111111111111111111111111111111"
	bob     = "22222222222222222222222222222222"
	coop    = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	solo    = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	ironman = "cccccccc-cccc-cccc-cccc-cccccccccccc"
)

func TestStoreProfilesRoundTripAndCoopDedupe(t *testing.T) {
	ctx := testDatabase(t)
	inventory := gzipBase64(t, strings.Repeat("sword ", 50))
	member := func(xp int) string {
		return `{"leveling":{"experience":` + itoa(xp) + `},"inventory":{"inv_contents":{"type":0,"data":"` + inventory + `"}}}`
	}

	now := time.Now().Truncate(time.Millisecond)
	aliceBody := `{"success":true,"profiles":[` +
		profileJSON(coop, "Apple", "", true, map[string]string{alice: member(5000), bob: member(100)}) + `,` +
		profileJSON(solo, "Banana", "ironman", false, map[string]string{alice: member(42)}) + `]}`
	bobBody := `{"success":true,"profiles":[` +
		profileJSON(coop, "Kiwi", "", true, map[string]string{alice: member(5000), bob: member(100)}) + `]}`

	if err := storeProfiles(ctx, alice, []byte(aliceBody), now); err != nil {
		t.Fatal(err)
	}
	if err := storeProfiles(ctx, bob, []byte(bobBody), now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	var blobs int
	if err := db.Postgres().QueryRow(ctx, `SELECT count(*) FROM blobs WHERE kind = 1`).Scan(&blobs); err != nil {
		t.Fatal(err)
	}
	if blobs != 2 {
		t.Fatalf("stored %d profile blobs, want 2 (the coop once)", blobs)
	}

	for uuid, original := range map[string]string{alice: aliceBody, bob: bobBody} {
		rebuilt, _, ok := LoadProfiles(ctx, uuid)
		if !ok {
			t.Fatalf("%s: nothing stored", uuid)
		}
		assertSameProfiles(t, []byte(original), rebuilt)
	}

	var mode int16
	if err := db.Postgres().QueryRow(ctx, `SELECT game_mode FROM profiles WHERE profile_id = $1`, mustUUID(t, solo)).Scan(&mode); err != nil || mode != 1 {
		t.Fatalf("solo profile mode = %d, err %v", mode, err)
	}
}

func TestLookupProfileID(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Now()
	both := map[string]string{alice: `{}`, bob: `{}`}
	store := func(player string, at time.Time, profiles ...string) {
		t.Helper()
		if err := storeProfiles(ctx, player, []byte(`{"success":true,"profiles":[`+strings.Join(profiles, ",")+`]}`), at); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(player, name, want string) {
		t.Helper()
		if got, ok := LookupProfileID(ctx, player, name); got != want || ok != (want != "") {
			t.Errorf("LookupProfileID(%s, %q) = %q, %v, want %q", player, name, got, ok, want)
		}
	}

	expect(alice, "Apple", "")
	store(alice, now, profileJSON(solo, "Banana", "", false, map[string]string{alice: `{}`}), profileJSON(coop, "Apple", "", true, both))
	store(bob, now, profileJSON(coop, "Kiwi", "", false, both))
	expect(alice, "apple", coop)
	expect(alice, "Banana", solo)
	expect(alice, "Kiwi", "") // Bob's name for the coop.
	expect(alice, "", coop)
	expect(bob, "", coop) // None is selected, so the first.

	// Alice left the coop and named a new profile after the same fruit.
	store(alice, now.Add(time.Minute), profileJSON(ironman, "Apple", "", true, map[string]string{alice: `{}`}))
	expect(alice, "Apple", ironman)
	expect(alice, "Banana", "")
	expect(alice, "", ironman)
}

func TestStoreProfilesMarksLeftAndDeletedProfiles(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Now()
	both := map[string]string{alice: `{}`, bob: `{}`}

	first := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, both) + `,` +
		profileJSON(solo, "Banana", "", false, map[string]string{alice: `{}`}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(first), now); err != nil {
		t.Fatal(err)
	}

	// Alice leaves the coop and deletes her solo profile.
	later := `{"success":true,"profiles":null}`
	if err := storeProfiles(ctx, alice, []byte(later), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	var coopDeleted, soloDeleted bool
	err := db.Postgres().QueryRow(ctx, `SELECT
		(SELECT deleted_at IS NOT NULL FROM profiles WHERE profile_id = $1),
		(SELECT deleted_at IS NOT NULL FROM profiles WHERE profile_id = $2)`, mustUUID(t, coop), mustUUID(t, solo)).
		Scan(&coopDeleted, &soloDeleted)
	if err != nil {
		t.Fatal(err)
	}
	if coopDeleted || !soloDeleted {
		t.Fatalf("coop deleted=%v (Bob is still on it), solo deleted=%v", coopDeleted, soloDeleted)
	}

	body, _, ok := LoadProfiles(ctx, alice)
	if !ok || string(body) != `{"success":true,"profiles":null}` {
		t.Fatalf("alice: %s %v", body, ok)
	}

	// An older response arriving late must not bring the profiles back.
	if err := storeProfiles(ctx, alice, []byte(first), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	body, _, _ = LoadProfiles(ctx, alice)
	if string(body) != `{"success":true,"profiles":null}` {
		t.Fatalf("an older response overwrote a newer one: %s", body)
	}
}

func TestEvictToBudgetDropsLeastRecentlyUsed(t *testing.T) {
	ctx := testDatabase(t)

	big := gzipBase64(t, randomText(400_000))
	for i, id := range []string{coop, solo, ironman} {
		body := []byte(`{"success":true,"members":{"x":{"items":{"data":"` + big + `"}}}}`)
		if err := storeBlob(ctx, id, kindMuseum, body, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Postgres().Exec(ctx, `UPDATE blobs SET accessed_on = current_date - $2::integer WHERE profile_id = $1`,
			mustUUID(t, id), 3-i); err != nil {
			t.Fatal(err)
		}
	}

	// Leave room for the light tables and a bit more than half of the blobs.
	var stored, light int64
	err := db.Postgres().QueryRow(ctx, `SELECT (SELECT sum(bytes) FROM blobs),
		pg_total_relation_size('players') + pg_total_relation_size('profiles') + pg_total_relation_size('profile_members')
			+ pg_total_relation_size('member_values') + pg_total_relation_size('profile_values') + pg_total_relation_size('stat_keys')
			+ pg_total_relation_size('resources') + pg_total_relation_size('codec_dicts')`).
		Scan(&stored, &light)
	if err != nil {
		t.Fatal(err)
	}
	limit := (float64(light) + float64(stored)*0.6) / blobShare
	t.Setenv("STORAGE_LIMIT_GB", strconv.FormatFloat(limit/(1<<30), 'g', -1, 64))

	if err := evictToBudget(ctx, db.Postgres()); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := LoadMuseum(ctx, coop); ok {
		t.Fatal("the least recently used blob survived")
	}
	if _, _, ok := LoadMuseum(ctx, ironman); !ok {
		t.Fatal("the most recently used blob was evicted")
	}
}

// TestStoreRealSample stores the storagebench sample and checks that every player's response comes back with the
// same content. Set SKYCRYPT_BENCHDATA to the benchdata directory.
func TestStoreRealSample(t *testing.T) {
	dir := os.Getenv("SKYCRYPT_BENCHDATA")
	if dir == "" {
		t.Skip("SKYCRYPT_BENCHDATA is not set")
	}
	ctx := testDatabase(t)

	entries, err := os.ReadDir(filepath.Join(dir, "players"))
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string][]byte{}
	var originalStored int
	start := time.Now()
	for i, entry := range entries {
		body, err := os.ReadFile(filepath.Join(dir, "players", entry.Name(), "profiles.json"))
		if err != nil {
			continue
		}
		bodies[entry.Name()] = body
		originalStored += len(plainEncoders.encoder.EncodeAll(body, nil))
		if err := storeProfiles(ctx, entry.Name(), body, start.Add(time.Duration(i)*time.Millisecond)); err != nil {
			t.Fatalf("%s: %v", entry.Name(), err)
		}
	}
	t.Logf("stored %d players in %v", len(bodies), time.Since(start).Round(time.Millisecond))

	// Train the profile dictionary from what is stored, rewrite everything with it, and compare again.
	for _, train := range []bool{false, true} {
		if train {
			samples, err := dictSamples(ctx, kindProfile)
			if err != nil {
				t.Fatal(err)
			}
			trained, err := trainWithZstdCommand(samples, 1, dictSize)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Postgres().Exec(ctx, `INSERT INTO codec_dicts (id, kind, data) VALUES (1, 1, $1)`, trained); err != nil {
				t.Fatal(err)
			}
			if err := useDict(kindProfile, 1, trained); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Postgres().Exec(ctx, `DELETE FROM blobs; UPDATE players SET profiles_fetched_at = NULL`); err != nil {
				t.Fatal(err)
			}
			for name, body := range bodies {
				if err := storeProfiles(ctx, name, body, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}

		var stored int64
		if err := db.Postgres().QueryRow(ctx, `SELECT sum(bytes) FROM blobs`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		t.Logf("dictionary=%v: %d players, old format %.1f MB, new blobs %.1f MB", train, len(bodies),
			float64(originalStored)/(1<<20), float64(stored)/(1<<20))

		var slowest time.Duration
		for name, body := range bodies {
			loadStart := time.Now()
			rebuilt, _, ok := LoadProfiles(ctx, name)
			slowest = max(slowest, time.Since(loadStart))
			if !ok {
				t.Fatalf("%s: nothing stored", name)
			}
			assertSameProfiles(t, body, rebuilt)
		}
		t.Logf("dictionary=%v: slowest load %v", train, slowest.Round(time.Millisecond))
	}
}

// assertSameProfiles checks that a rebuilt response holds the same profiles, the same requester fields and the same
// JSON and NBT content as the original, apart from droppedNBTTags.
func assertSameProfiles(t *testing.T, original, rebuilt []byte) {
	t.Helper()
	var a, b struct {
		Profiles []json.RawMessage `json:"profiles"`
	}
	if err := json.Unmarshal(original, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rebuilt, &b); err != nil {
		t.Fatalf("rebuilt body is not JSON: %v", err)
	}
	if len(a.Profiles) != len(b.Profiles) {
		t.Fatalf("%d profiles, want %d", len(b.Profiles), len(a.Profiles))
	}
	for i := range a.Profiles {
		idA, nameA, objectA, err := SplitProfile(a.Profiles[i])
		if err != nil {
			t.Fatal(err)
		}
		idB, nameB, objectB, err := SplitProfile(b.Profiles[i])
		if err != nil {
			t.Fatal(err)
		}
		if idA != idB || nameA != nameB || isSelected(a.Profiles[i]) != isSelected(b.Profiles[i]) {
			t.Fatalf("profile %d: got %s %q selected=%v, want %s %q selected=%v", i, idB, nameB,
				isSelected(b.Profiles[i]), idA, nameA, isSelected(a.Profiles[i]))
		}
		packedA, _ := Pack(objectA)
		packedA = withoutDroppedTags(t, packedA)
		packedB, _ := Pack(objectB)
		if !sameContent(packedA, packedB) {
			t.Fatalf("profile %s changed", idA)
		}
	}
}

func withoutDroppedTags(t *testing.T, container []byte) []byte {
	t.Helper()
	payloads, text, err := containerParts(container)
	if err != nil {
		t.Fatal(err)
	}
	for i, payload := range payloads {
		if dropped, err := dropTags(payload, droppedNBTTags); err == nil {
			payloads[i] = dropped
		}
	}
	return buildContainer(payloads, text)
}

func mustUUID(t *testing.T, value string) [16]byte {
	t.Helper()
	id, err := parseUUID(value)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func randomText(n int) string {
	out := make([]byte, n)
	state := uint32(1)
	for i := range out {
		state = state*1664525 + 1013904223
		out[i] = 'a' + byte(state>>24)%26
	}
	return string(out)
}

func TestStoredBodiesAndNamesLoad(t *testing.T) {
	ctx := testDatabase(t)
	garden := `{"success":true,"garden":{"uuid":"` + coop + `"}}`
	if err := IngestFetched(ctx, "garden", coop, []byte(garden), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := storeIdentity(ctx, alice, "Alice", time.Now()); err != nil {
		t.Fatal(err)
	}
	SaveResource(ctx, "skyblock_collections", []byte(`{"success":true}`))

	if body, _, ok := LoadGarden(ctx, coop); !ok || string(body) != garden {
		t.Errorf("garden: %s %v", body, ok)
	}
	if uuid, name, seenAt, ok := LookupUUID(ctx, "ALICE"); !ok || seenAt.IsZero() || uuid != alice || name != "Alice" {
		t.Errorf("uuid: %s %s %v", uuid, name, ok)
	}
	if name, ok := LookupName(ctx, alice); !ok || name != "Alice" {
		t.Errorf("name: %s %v", name, ok)
	}
	if body, ok := LoadResource(ctx, "skyblock_collections"); !ok || string(body) != `{"success":true}` {
		t.Errorf("resource: %s %v", body, ok)
	}
}

// Data from a sync partner goes through the same newer-data checks as our own fetches.
func TestIngestFetchedKeepsNewerData(t *testing.T) {
	ctx := testDatabase(t)
	now := time.Now().Truncate(time.Millisecond)
	body := func(xp int) []byte {
		return []byte(`{"success":true,"profiles":[` +
			profileJSON(solo, "Banana", "", true, map[string]string{alice: `{"leveling":{"experience":` + itoa(xp) + `}}`}) + `]}`)
	}

	if err := IngestFetched(ctx, "profiles", alice, body(500), now); err != nil {
		t.Fatal(err)
	}
	if err := IngestFetched(ctx, "profiles", alice, body(100), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	stored, fetchedAt, ok := LoadProfiles(ctx, alice)
	if !ok || !fetchedAt.Equal(now) {
		t.Fatalf("stored fetchedAt %v ok %v, want %v", fetchedAt, ok, now)
	}
	assertSameProfiles(t, body(500), stored)

	if err := IngestFetched(ctx, "player", alice, []byte(`{"success":false}`), now); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := LoadPlayer(ctx, alice); ok {
		t.Fatal("a success: false player was stored")
	}
	if err := IngestFetched(ctx, "auctions", alice, body(1), now); err == nil {
		t.Fatal("unknown kind accepted")
	}
}
