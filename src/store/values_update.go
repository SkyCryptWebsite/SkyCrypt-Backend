package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"time"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
	"github.com/jackc/pgx/v5"
	jsoniter "github.com/json-iterator/go"
)

// memberUpdate is what one profiles response says about one member.
type memberUpdate struct {
	uuid    [16]byte
	removed bool
	values  map[string]int64
	hidden  map[string]bool
}

// profileValueUpdate is one profile of a profiles response, as the leaderboards need it.
type profileValueUpdate struct {
	id       [16]byte
	gameMode int16
	members  []memberUpdate
	// networth holds each member computed from this response; members left out (inventory API off) keep theirs.
	networth map[[16]byte]map[string]int64
}

// updateProfileValues stores the values of every member of a profile and the coop sums, and moves them on the
// boards. Members missing from the response are handled by reconcileMembers.
func updateProfileValues(ctx context.Context, update profileValueUpdate, seenAt time.Time) error {
	return withProfileLock(ctx, update.id, func() error {
		return updateProfileValuesLocked(ctx, update, seenAt)
	})
}

func updateProfileValuesLocked(ctx context.Context, update profileValueUpdate, seenAt time.Time) error {
	pool := postgres()
	uuids := make([][16]byte, len(update.members))
	for i, m := range update.members {
		uuids[i] = m.uuid
	}

	rows, err := pool.Query(ctx, `SELECT m.id, m.player_uuid, h.uuid IS NOT NULL, v.seen_at, v.game_mode, v.ranked, v.data
		FROM profile_members m
		LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
		LEFT JOIN member_values v ON v.member_id = m.id
		WHERE m.profile_id = $1 AND m.player_uuid = ANY($2)`, update.id, uuids)
	if err != nil {
		return err
	}
	type stored struct {
		id      int64
		hidden  bool
		old     *boardState
		oldSeen time.Time
		data    []byte
	}
	byUUID := map[[16]byte]stored{}
	for rows.Next() {
		var s stored
		var uuid [16]byte
		var oldSeen *time.Time
		var oldMode *int16
		var oldRanked *bool
		if err := rows.Scan(&s.id, &uuid, &s.hidden, &oldSeen, &oldMode, &oldRanked, &s.data); err != nil {
			rows.Close()
			return err
		}
		if oldSeen != nil {
			s.oldSeen = *oldSeen
			s.old = &boardState{mode: *oldMode, ranked: *oldRanked}
		}
		byUUID[uuid] = s
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	coop := map[string]int64{}
	for _, m := range update.members {
		s, ok := byUUID[m.uuid]
		if !ok {
			continue
		}
		fresh := m.values
		keepNetworth := false
		if nw, ok := update.networth[m.uuid]; ok {
			for key, value := range nw {
				fresh[key] = value
			}
		} else {
			keepNetworth = true
		}

		var oldValues valueSet
		if s.old != nil {
			// Not while the rows above are open; see entryDetails.
			if oldValues, err = decodeValues(ctx, s.data, s.oldSeen); err != nil {
				s.old = nil
			} else {
				s.old.values = oldValues
			}
		}
		merged := mergeValues(oldValues, fresh, m.hidden, seenAt, func(key string) bool {
			return !keepNetworth || hiddenCategory(key) != hiddenInventory
		})
		if keepNetworth && !m.hidden[hiddenInventory] {
			// Not recomputed because the profile didn't change, not because it was hidden: still current.
			for key, value := range merged {
				if hiddenCategory(key) == hiddenInventory {
					value.updatedAt = latest(value.updatedAt, seenAt)
					merged[key] = value
				}
			}
		}
		now := boardState{values: merged, mode: update.gameMode, ranked: !m.removed && !s.hidden}

		if err := saveMemberValues(ctx, s.id, latest(s.oldSeen, seenAt), now); err != nil {
			return err
		}
		if err := syncBoards(ctx, memberEntity(s.id), rankedOnly(s.old), now); err != nil {
			fmt.Printf("[STORE] could not update leaderboards for member %d: %v\n", s.id, err)
		}

		// A coop keeps what members who left brought in. Hidden players don't count towards their coop's entries either.
		if !s.hidden {
			for key, value := range merged {
				if item, ok := strings.CutPrefix(key, "collection:"); ok {
					coop["coop_collection:"+item] += value.value
				} else if key == "skill:social" {
					coop["coop_skill:social"] += value.value
				}
			}
		}
	}

	return updateProfileRecordLocked(ctx, update.id, seenAt, coop, isCoopKey)
}

func rankedOnly(state *boardState) *boardState {
	if state == nil || !state.ranked {
		return nil
	}
	return state
}

// saveMemberValues writes a member's record. Callers hold the profile lock and merged with what was stored, so the
// write always wins; seenAt is the newest fetch the record reflects.
func saveMemberValues(ctx context.Context, memberID int64, seenAt time.Time, state boardState) error {
	data, err := encodeValues(ctx, state.values, seenAt)
	if err != nil {
		return err
	}
	_, err = postgres().Exec(ctx, `INSERT INTO member_values (member_id, seen_at, version, game_mode, ranked, data)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (member_id) DO UPDATE SET seen_at = excluded.seen_at, version = excluded.version,
			game_mode = excluded.game_mode, ranked = excluded.ranked, data = excluded.data`,
		memberID, seenAt, statsVersion, state.mode, state.ranked, data)
	return err
}

// updateProfileRecordLocked replaces the keys owns says belong to this update (coop collections or the garden) and
// keeps the rest of the profile's record. The caller holds the profile lock.
func updateProfileRecordLocked(ctx context.Context, profileID [16]byte, seenAt time.Time, fresh map[string]int64, owns func(string) bool) error {
	pool := postgres()
	var id int64
	var mode int16
	var deleted, hidden bool
	var oldSeen *time.Time
	var oldMode *int16
	var oldRanked *bool
	var data []byte
	err := pool.QueryRow(ctx, `SELECT p.id, p.game_mode, p.deleted_at IS NOT NULL,
			-- A profile whose every active member is hidden is off the profile boards too.
			NOT EXISTS (SELECT 1 FROM profile_members m LEFT JOIN lb_hidden h ON h.uuid = m.player_uuid
				WHERE m.profile_id = p.profile_id AND m.removed_at IS NULL AND h.uuid IS NULL),
			v.seen_at, v.game_mode, v.ranked, v.data
		FROM profiles p LEFT JOIN profile_values v USING (profile_id) WHERE p.profile_id = $1`, profileID).
		Scan(&id, &mode, &deleted, &hidden, &oldSeen, &oldMode, &oldRanked, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		// A garden fetched before its profile: the next garden fetch after the profile is stored ranks it.
		return nil
	}
	if err != nil {
		return err
	}

	var old *boardState
	recordSeen := seenAt
	if oldSeen != nil {
		recordSeen = latest(*oldSeen, seenAt)
		if values, err := decodeValues(ctx, data, *oldSeen); err == nil {
			old = &boardState{values: values, mode: *oldMode, ranked: *oldRanked}
		}
	}
	var oldValues valueSet
	if old != nil {
		oldValues = old.values
	}
	now := boardState{values: mergeValues(oldValues, fresh, nil, seenAt, owns), mode: mode, ranked: !deleted && !hidden}

	encoded, err := encodeValues(ctx, now.values, recordSeen)
	if err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `INSERT INTO profile_values (profile_id, seen_at, version, game_mode, ranked, data)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (profile_id) DO UPDATE SET seen_at = excluded.seen_at, version = excluded.version,
			game_mode = excluded.game_mode, ranked = excluded.ranked, data = excluded.data`,
		profileID, recordSeen, statsVersion, now.mode, now.ranked, encoded); err != nil {
		return err
	}
	return syncBoards(ctx, profileEntity(id), rankedOnly(old), now)
}

// updateGardenValues ranks a profile's garden level and crop milestones.
func updateGardenValues(ctx context.Context, profileID [16]byte, body []byte, seenAt time.Time) error {
	var garden gardenJSON
	if err := jsoniter.ConfigCompatibleWithStandardLibrary.Unmarshal(body, &garden); err != nil {
		return err
	}
	values := gardenStatValues(&garden)
	return withProfileLock(ctx, profileID, func() error {
		return updateProfileRecordLocked(ctx, profileID, seenAt, values, isGardenKey)
	})
}

// profileNetworth computes networth and non-cosmetic networth for every member of a raw profile object, with the
// museum stored for the profile if there is one. Members whose inventory API is off (no inv_contents) are left out, so
// their last known networth stays. The second result is the same members' networth for Wrapped, with the
// unsoulbound totals. It is empty until the profile's museum is known: Hypixel's museum is only fetched for profiles
// somebody opens, and adding it later would look like the player had earned it.
func profileNetworth(ctx context.Context, profileID [16]byte, object []byte) (ranked, snapshot map[[16]byte]map[string]int64) {
	// Workers and the backfill call this, and nothing above them recovers: one odd item would end the process, and
	// again at every start.
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("[STORE] networth of profile %s failed: %v\n%s\n", dashedUUID(profileID), r, debug.Stack())
			ranked, snapshot = nil, nil
		}
	}()
	var profile struct {
		Members map[string]skycrypttypes.Member `json:"members"`
		Banking *skycrypttypes.Banking          `json:"banking"`
	}
	if err := profileDecoder.Unmarshal(object, &profile); err != nil {
		return nil, nil
	}
	var bank float64
	if profile.Banking != nil && profile.Banking.Balance != nil {
		bank = *profile.Banking.Balance
	}

	var museums map[string]*skycrypttypes.Museum
	hasMuseum := false
	if body, _, ok := readBlob(ctx, formatUUID(profileID), kindMuseum); ok && len(body) > 0 {
		museums, hasMuseum = parseMuseums(body), true
	}

	ranked, snapshot = map[[16]byte]map[string]int64{}, map[[16]byte]map[string]int64{}
	for uuidText, member := range profile.Members {
		// With the API off Hypixel still sends the sacks bag, which would replace their networth with a fraction of it.
		if member.Inventory == nil || member.Inventory.Inventory.Data == "" {
			continue
		}
		uuid, err := parseUUID(uuidText)
		if err != nil {
			continue
		}
		member := member
		calculator, err := skyhelpernetworthgo.NewProfileNetworthCalculator(&member, museums[uuidText], bank)
		if err != nil {
			continue
		}
		normal, nonCosmetic := calculator.GetNetworthAndNonCosmetic(skyhelpernetworthgo.NetworthOptions{OnlyNetworth: true})
		values := map[string]int64{}
		if normal != nil && normal.Networth > 0 {
			values["networth"] = int64(math.Round(normal.Networth))
		}
		if nonCosmetic != nil && nonCosmetic.Networth > 0 {
			values["networth_noncosmetic"] = int64(math.Round(nonCosmetic.Networth))
		}
		ranked[uuid] = values
		if hasMuseum && normal != nil && nonCosmetic != nil && normal.Networth > 0 {
			snapshot[uuid] = map[string]int64{
				"networth:total":                   roundStat(normal.Networth),
				"networth:unsoulbound":             roundStat(normal.UnsoulboundNetworth),
				"networth:total_noncosmetic":       roundStat(nonCosmetic.Networth),
				"networth:unsoulbound_noncosmetic": roundStat(nonCosmetic.UnsoulboundNetworth),
			}
		}
	}
	return ranked, snapshot
}
