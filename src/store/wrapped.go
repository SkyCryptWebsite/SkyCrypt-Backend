package store

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
	"github.com/jackc/pgx/v5"

	"skycrypt/src/constants"
	"skycrypt/src/models"
	"skycrypt/src/security"
	"skycrypt/src/utility"
	"skycrypt/src/wrapped"
)

// This file reads a player's Wrapped record (see src/wrapped) out of what ingest stores, and copies in the players who
// were stored before Wrapped existed.

// gameModeBingo profiles only live for one event, so they have nothing to compare.
const gameModeBingo = 3

// looseNumber reads a number, and anything else as 0, so one odd field can't cost a player the rest.
type looseNumber float64

func (n *looseNumber) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseFloat(string(data), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		value = 0
	}
	*n = looseNumber(value)
	return nil
}

// activityJSON is the part of a member only Wrapped reads.
type activityJSON struct {
	Dungeons struct {
		Secrets looseNumber `json:"secrets"`
	} `json:"dungeons"`
	PlayerStats struct {
		HighestCrit       looseNumber `json:"highest_critical_damage"`
		SeaCreatureKills  looseNumber `json:"sea_creature_kills"`
		MythologicalKills struct {
			Kills looseNumber `json:"kills"`
		} `json:"mythos"`
		ItemsFished struct {
			Total looseNumber `json:"total"`
		} `json:"items_fished"`
		Auctions struct {
			Earned looseNumber `json:"gold_earned"`
			Spent  looseNumber `json:"gold_spent"`
		} `json:"auctions"`
		Pets struct {
			XP looseNumber `json:"total_exp_gained"`
		} `json:"pets"`
	} `json:"player_stats"`
	MiningCore struct {
		Mithril       looseNumber `json:"powder_mithril"`
		MithrilSpent  looseNumber `json:"powder_spent_mithril"`
		Gemstone      looseNumber `json:"powder_gemstone"`
		GemstoneSpent looseNumber `json:"powder_spent_gemstone"`
		Glacite       looseNumber `json:"powder_glacite"`
		GlaciteSpent  looseNumber `json:"powder_spent_glacite"`
		Crystals      map[string]struct {
			Placed looseNumber `json:"total_placed"`
		} `json:"crystals"`
	} `json:"mining_core"`
	Glacite struct {
		Mineshafts looseNumber            `json:"mineshafts_entered"`
		Corpses    map[string]looseNumber `json:"corpses_looted"`
	} `json:"glacite_player_data"`
	Jacob struct {
		Contests map[string]json.RawMessage `json:"contests"`
	} `json:"jacobs_contest"`
	Foraging struct {
		TreeGifts map[string]looseNumber `json:"tree_gifts"`
	} `json:"foraging"`
	TrophyFish struct {
		Total looseNumber `json:"total_caught"`
	} `json:"trophy_fish"`
	Events struct {
		Easter struct {
			Chocolate looseNumber `json:"total_chocolate"`
		} `json:"easter"`
	} `json:"events"`
}

// nucleusCrystals are the crystals one Crystal Nucleus run places. Hypixel's own count of runs stops at 50.
var nucleusCrystals = []string{"jade_crystal", "amber_crystal", "amethyst_crystal", "sapphire_crystal", "topaz_crystal"}

func (a *activityJSON) values() map[string]int64 {
	values := map[string]int64{}
	set := func(key string, value looseNumber) { values[key] = roundStat(float64(value)) }

	set("dungeons:secrets", a.Dungeons.Secrets)
	set("mythological:kills", a.PlayerStats.MythologicalKills.Kills)
	set("combat:highest_crit", a.PlayerStats.HighestCrit)
	set("powder:mithril", collectedPowder(a.MiningCore.Mithril, a.MiningCore.MithrilSpent))
	set("powder:gemstone", collectedPowder(a.MiningCore.Gemstone, a.MiningCore.GemstoneSpent))
	set("powder:glacite", collectedPowder(a.MiningCore.Glacite, a.MiningCore.GlaciteSpent))
	runs := looseNumber(math.Inf(1))
	for _, crystal := range nucleusCrystals {
		runs = min(runs, a.MiningCore.Crystals[crystal].Placed)
	}
	set("mining:nucleus_runs", runs)
	set("mining:mineshafts", a.Glacite.Mineshafts)
	for corpse, count := range a.Glacite.Corpses {
		set("corpses:"+corpse, count)
	}
	set("farming:contests", looseNumber(len(a.Jacob.Contests)))
	for tree, count := range a.Foraging.TreeGifts {
		// milestone_tier_claimed sits between the trees.
		if tree == strings.ToUpper(tree) {
			set("tree_gifts:"+strings.ToLower(tree), count)
		}
	}
	set("fishing:items", a.PlayerStats.ItemsFished.Total)
	set("fishing:sea_creatures", a.PlayerStats.SeaCreatureKills)
	set("fishing:trophy_fish", a.TrophyFish.Total)
	set("auctions:earned", a.PlayerStats.Auctions.Earned)
	set("auctions:spent", a.PlayerStats.Auctions.Spent)
	set("chocolate:total", a.Events.Easter.Chocolate)
	set("pets:xp", a.PlayerStats.Pets.XP)
	return values
}

// collectedPowder follows getPowderAmount in src/stats/mining.go, which says why powder_{type}_total can't be used.
func collectedPowder(powder, spent looseNumber) looseNumber {
	if powder < spent {
		return powder + spent
	}
	return powder
}

func roundStat(value float64) int64 {
	return int64(min(math.Round(value), math.MaxInt64/2))
}

// wrappedPart says which part of a record a leaderboard value belongs to and under which key, or 0 for values Wrapped
// leaves out: run times, sums of other values, and everything counted per mob.
func wrappedPart(key string) (wrapped.Part, string) {
	group, rest, _ := strings.Cut(key, ":")
	switch group {
	case "skyblock_level":
		return wrapped.PartProgress, key
	case "skill":
		return wrapped.PartSkills, key
	case "slayer", "kuudra":
		if rest != "total" {
			return wrapped.PartProgress, key
		}
	case "dungeons":
		if rest == "catacombs" || strings.HasPrefix(rest, "class:") ||
			(strings.HasSuffix(rest, ":completions") && !strings.HasSuffix(rest, ":total:completions")) {
			return wrapped.PartProgress, key
		}
	case "kills", "deaths":
		if rest == "total" {
			return wrapped.PartProgress, key
		}
	case "pests":
		if rest != "total" {
			// Older records hold some kills under a second name, such as pests:rat_1.
			return wrapped.PartProgress, strings.TrimSuffix(key, "_1")
		}
	case "collection":
		// Hypixel also sends collections for items that have none.
		if wrapped.Known(key) || isCollection(rest) {
			return wrapped.PartCollections, key
		}
	}
	return 0, ""
}

func isCollection(id string) bool {
	for _, category := range constants.Collections() {
		for _, item := range category.Collections {
			if item.Id == id {
				return true
			}
		}
	}
	return false
}

// memberParts sorts a member's leaderboard values into parts. Hidden categories are left out, not stored as 0.
func memberParts(values map[string]int64, hidden map[string]bool, at time.Time) wrapped.Record {
	parts := map[wrapped.Part]map[string]int64{wrapped.PartProgress: {}}
	if !hidden[hiddenSkills] {
		parts[wrapped.PartSkills] = map[string]int64{}
	}
	if !hidden[hiddenCollections] {
		parts[wrapped.PartCollections] = map[string]int64{}
	}
	for key, value := range values {
		if part, name := wrappedPart(key); parts[part] != nil {
			parts[part][name] += value
		}
	}
	record := wrapped.Record{}
	for part, values := range parts {
		record.Set(part, at, values)
	}
	return record
}

func parseMuseums(body []byte) map[string]*skycrypttypes.Museum {
	var response models.HypixelMuseumResponse
	if profileDecoder.Unmarshal(body, &response) != nil {
		return nil
	}
	return response.Members
}

// captureWrapped saves the members of a fetched profile for Wrapped.
func captureWrapped(ctx context.Context, p profileWrite, networth map[[16]byte]map[string]int64, at time.Time) error {
	if !wrapped.Enabled() || p.gameMode == gameModeBingo {
		return nil
	}
	var object struct {
		Members map[string]*activityJSON `json:"members"`
	}
	activityErr := profileDecoder.Unmarshal(p.object, &object)

	records := map[[16]byte]wrapped.Record{}
	for _, m := range p.members {
		if m.removed {
			continue
		}
		record := memberParts(m.values, m.hidden, at)
		if activity := object.Members[formatUUID(m.uuid)]; activity != nil && activityErr == nil {
			record.Set(wrapped.PartActivity, at, activity.values())
		}
		if values, ok := networth[m.uuid]; ok {
			record.Set(wrapped.PartNetworth, at, values)
		}
		records[m.uuid] = record
	}
	if err := wrapped.Save(ctx, p.id, p.gameMode, records); err != nil {
		return err
	}
	if activityErr != nil {
		return fmt.Errorf("could not read the activity of profile %s: %w", formatUUID(p.id), activityErr)
	}
	return nil
}

// captureWrappedMuseum saves the museum XP of a fetched museum response. isNew says the profile's museum wasn't known
// before: its networth was left out until now, so it is computed from the stored profile.
func captureWrappedMuseum(ctx context.Context, profileText string, body []byte, isNew bool, at time.Time) error {
	if !wrapped.Enabled() {
		return nil
	}
	profileID, err := parseUUID(profileText)
	if err != nil {
		return err
	}
	players, mode, err := activeMembers(ctx, profileID)
	if err != nil || len(players) == 0 || mode == gameModeBingo {
		return err
	}

	records := map[[16]byte]wrapped.Record{}
	if museum := constants.Museum(); len(museum.DonationXP) > 0 {
		museums := parseMuseums(body)
		for _, player := range players {
			records[player] = wrapped.Record{}
			// A member who isn't in the response has their museum hidden.
			if own := museums[formatUUID(player)]; own != nil {
				var donated []string
				if own.Items != nil {
					donated = slices.Collect(maps.Keys(*own.Items))
				}
				records[player].Set(wrapped.PartMuseum, at, map[string]int64{"museum:xp": museum.DonatedXP(donated)})
			}
		}
	}
	if isNew {
		if object, fetchedAt, ok := readBlob(ctx, profileText, kindProfile); ok && len(object) > 0 {
			_, networth := profileNetworth(ctx, profileID, object)
			for _, player := range players {
				if values, ok := networth[player]; ok {
					if records[player] == nil {
						records[player] = wrapped.Record{}
					}
					records[player].Set(wrapped.PartNetworth, fetchedAt, values)
				}
			}
		}
	}
	return wrapped.Save(ctx, profileID, mode, records)
}

func activeMembers(ctx context.Context, profileID [16]byte) ([][16]byte, int16, error) {
	rows, err := postgres().Query(ctx, `SELECT m.player_uuid, p.game_mode FROM profile_members m JOIN profiles p USING (profile_id)
		WHERE m.profile_id = $1 AND m.removed_at IS NULL AND p.deleted_at IS NULL`, profileID)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var players [][16]byte
	var mode int16
	for rows.Next() {
		var player [16]byte
		if err := rows.Scan(&player, &mode); err != nil {
			return nil, 0, err
		}
		players = append(players, player)
	}
	return players, mode, rows.Err()
}

const (
	wrappedCopyEvery = 10 * time.Minute
	wrappedCopyBatch = 200
	wrappedCopyDone  = "done"
	// Pricing every stored profile takes hours; the pauses leave the CPU to requests.
	wrappedCopyPause = 10 * time.Millisecond
)

// runWrappedCopy copies every player the store already has into the snapshots, once, so players who aren't looked up
// again before the next one are in it too. It continues where it stopped after a restart.
func runWrappedCopy() {
	for ; ; time.Sleep(wrappedCopyEvery) {
		if !wrapped.Enabled() || postgres() == nil {
			continue
		}
		// Without prices or Hypixel's items, networth and museums would be missing from every record.
		if len(constants.Collections()) == 0 || len(constants.Museum().DonationXP) == 0 {
			continue
		}
		if _, err := skyhelpernetworthgo.GetPrices(true, 0, 0); err != nil {
			continue
		}
		if err := copyIntoWrapped(context.Background()); err != nil {
			logWrappedFailure(fmt.Errorf("copying stored players stopped: %w", err))
		}
	}
}

func copyIntoWrapped(ctx context.Context) error {
	// The first copy stored the wrong powder, so it runs again under a new name.
	const state = "copy of stored players 2"
	if at, err := wrapped.State(ctx, state); err != nil || at == wrappedCopyDone {
		return err
	}
	release, ok, err := wrapped.LockCopy(ctx)
	if err != nil || !ok {
		return err
	}
	defer release()
	// Another host may have moved on while this one waited for its turn.
	position, err := wrapped.State(ctx, state)
	if err != nil || position == wrappedCopyDone {
		return err
	}
	var last [16]byte
	if position != "" {
		if last, err = parseUUID(position); err != nil {
			return err
		}
	}

	fmt.Println("[WRAPPED] copying stored players in")
	start := time.Now()
	profiles, failed := 0, 0
	for {
		pool := postgres()
		rows, err := pool.Query(ctx, `SELECT profile_id, game_mode FROM profiles
			WHERE profile_id > $1 AND deleted_at IS NULL AND game_mode <> $2 ORDER BY profile_id LIMIT $3`, last, gameModeBingo, wrappedCopyBatch)
		if err != nil {
			return err
		}
		type profile struct {
			ID   [16]byte
			Mode int16
		}
		batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[profile])
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, p := range batch {
			if err := copyProfile(ctx, p.ID, p.Mode); err != nil {
				// One bad profile is skipped, but a database that went away must not skip the rest.
				if pool.Ping(ctx) != nil || !wrapped.Reachable(ctx) {
					return err
				}
				failed++
				fmt.Printf("[WRAPPED] could not copy profile %s: %v\n", formatUUID(p.ID), security.RedactError(err))
			}
			profiles++
		}
		last = batch[len(batch)-1].ID
		if err := wrapped.SetState(ctx, state, hex.EncodeToString(last[:])); err != nil {
			return err
		}
	}
	if err := wrapped.SetState(ctx, state, wrappedCopyDone); err != nil {
		return err
	}
	took := time.Since(start).Round(time.Second)
	fmt.Printf("[WRAPPED] copied the players of %d stored profiles in %v; %d failed\n", profiles, took, failed)
	event := utility.Event{
		Level: utility.EventGood, Icon: utility.IconWrapped, Title: "Wrapped has every stored player",
		Text: fmt.Sprintf("Copied **%s** profiles in **%v**.", utility.AddCommas(profiles), took),
	}
	if failed > 0 {
		event.Level, event.Icon = utility.EventWarning, utility.IconWarning
		event.Text += fmt.Sprintf(" **%s** failed.", utility.AddCommas(failed))
	}
	utility.ReportEvent(event)
	return nil
}

// copyProfile saves what the store has on a profile: the leaderboard values, which are never evicted, and the full
// body when it is still there.
func copyProfile(ctx context.Context, profileID [16]byte, mode int16) error {
	rows, err := postgres().Query(ctx, `SELECT m.player_uuid, v.seen_at, v.data FROM member_values v
		JOIN profile_members m ON m.id = v.member_id WHERE m.profile_id = $1 AND m.removed_at IS NULL`, profileID)
	if err != nil {
		return err
	}
	type member struct {
		Player [16]byte
		SeenAt time.Time
		Data   []byte
	}
	members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[member])
	if err != nil {
		return err
	}
	records := map[[16]byte]wrapped.Record{}
	for _, m := range members {
		values, err := decodeValues(ctx, m.Data, m.SeenAt)
		if err != nil {
			return err
		}
		records[m.Player] = storedParts(values, m.SeenAt)
	}
	if err := wrapped.Save(ctx, profileID, mode, records); err != nil {
		return err
	}

	object, fetchedAt, ok := readBlob(ctx, formatUUID(profileID), kindProfile)
	if !ok || len(object) == 0 {
		return nil
	}
	var light profileLight
	if err := profileDecoder.Unmarshal(object, &light); err != nil {
		return err
	}
	write, err := lightProfile(profileID, light, object)
	if err != nil {
		return err
	}
	_, networth := profileNetworth(ctx, profileID, object)
	time.Sleep(wrappedCopyPause)
	if err := captureWrapped(ctx, write, networth, fetchedAt); err != nil {
		return err
	}
	if museum, museumAt, ok := readBlob(ctx, formatUUID(profileID), kindMuseum); ok && len(museum) > 0 {
		return captureWrappedMuseum(ctx, formatUUID(profileID), museum, false, museumAt)
	}
	return nil
}

// storedParts turns a member's stored leaderboard values into a record. A category that was hidden keeps the time it
// was last visible. Their networth is left out: it doesn't say whether the museum was in it, and has no unsoulbound one.
func storedParts(values valueSet, seenAt time.Time) wrapped.Record {
	byTime := map[wrapped.Part]time.Time{}
	parts := map[wrapped.Part]map[string]int64{wrapped.PartProgress: {}}
	for key, value := range values {
		part, name := wrappedPart(key)
		if part == 0 {
			continue
		}
		if parts[part] == nil {
			parts[part] = map[string]int64{}
		}
		parts[part][name] += value.value
		byTime[part] = latest(byTime[part], value.updatedAt)
	}
	record := wrapped.Record{}
	for part, values := range parts {
		at := byTime[part]
		if at.IsZero() {
			at = seenAt
		}
		record.Set(part, at, values)
	}
	return record
}

// logWrappedFailure notes that something wasn't saved. The player's next fetch tries again.
func logWrappedFailure(err error) {
	fmt.Printf("[WRAPPED] %s\n", oneLine(security.RedactError(err).Error()))
}
