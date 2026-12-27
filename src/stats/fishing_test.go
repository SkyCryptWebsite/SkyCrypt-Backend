package stats

import (
	"os"
	"path/filepath"
	"testing"

	"skycrypt/src/constants"
)

func TestSeaCreatureKillsAddUpLevels(t *testing.T) {
	kills := killsByMob(map[string]float64{
		"sea_walker": 5, "sea_walker_4": 7, "reindrake_100": 2,
		"pond_squid": 1, "pond_squid_1": 1, "pond_squid_300": 3,
	})
	for id, want := range map[string]float64{"sea_walker": 12, "reindrake": 2, "pond_squid": 2, "pond_squid_2": 3} {
		if kills[id] != want {
			t.Errorf("%s = %v, want %v", id, kills[id], want)
		}
	}
}

func TestEverySeaCreatureHasAnImage(t *testing.T) {
	for _, ids := range [][]string{constants.WATER_SEA_CREATURES, constants.LAVA_SEA_CREATURES} {
		for _, id := range ids {
			if _, err := os.Stat(filepath.Join("..", "..", "assets", "static", "sea_creatures", id+".webp")); err != nil {
				t.Error(err)
			}
		}
	}
}
