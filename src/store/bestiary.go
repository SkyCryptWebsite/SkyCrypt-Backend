package store

import (
	"strconv"
	"strings"
)

// Kill and death boards count from the bestiary: player_stats has its own counts per mob, but misses many kills and
// lists some mobs twice. The bestiary counts every level of a mob apart ("zombie_1", "zombie_7"); boards add them up.

// bestiaryPrefix keeps these apart from the "kills:zombie" values older records hold, which came from player_stats.
const bestiaryPrefix = "bestiary:"

type bestiaryJSON struct {
	// last_killed_mob, a name, sits between the kills.
	Kills  map[string]looseNumber `json:"kills"`
	Deaths map[string]looseNumber `json:"deaths"`
}

// sharedMobIDs are different mobs that Hypixel only tells apart by their level.
var sharedMobIDs = map[string]string{
	"goblin_50":           "golden_goblin",
	"goblin_500":          "diamond_goblin",
	"pond_squid_300":      "plhlegblast",
	"unburried_zombie_60": "golden_ghoul",
}

// mobID is the mob a bestiary id counts, whatever its level.
func mobID(id string) string {
	if mob, ok := sharedMobIDs[id]; ok {
		return mob
	}
	if i := strings.LastIndexByte(id, '_'); i > 0 {
		if _, err := strconv.ParseUint(id[i+1:], 10, 32); err == nil {
			return id[:i]
		}
	}
	return id
}

// values returns the kills, deaths and pests boards' values.
func (b *bestiaryJSON) values() map[string]float64 {
	values := map[string]float64{}
	for id, count := range b.Kills {
		mob := mobID(id)
		values[bestiaryPrefix+"kills:total"] += float64(count)
		if pest, ok := strings.CutPrefix(mob, "pest_"); ok {
			values["pests:"+pest] += float64(count)
			values["pests:total"] += float64(count)
			continue
		}
		values[bestiaryPrefix+"kills:"+mob] += float64(count)
	}
	for id, count := range b.Deaths {
		values[bestiaryPrefix+"deaths:total"] += float64(count)
		values[bestiaryPrefix+"deaths:"+mobID(id)] += float64(count)
	}
	return values
}

// unranked reports whether a value has no board: Wrapped's totals, and what older records hold from player_stats.
func unranked(key string) bool {
	return strings.HasPrefix(key, "kills:") || strings.HasPrefix(key, "deaths:")
}

// BoardID is the public id of a board, and BoardKey the key of a public id. They only differ for kills and deaths.
// Ids from when every level had its own board ("kills:agarimoo_35") lead to the mob's board.
func BoardID(key string) string { return strings.TrimPrefix(key, bestiaryPrefix) }

func BoardKey(id string) string {
	group, mob, _ := strings.Cut(id, ":")
	switch group {
	case "kills", "deaths":
		return bestiaryPrefix + group + ":" + mobID(mob)
	case "pests":
		return group + ":" + mobID(mob)
	}
	return id
}
