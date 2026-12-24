package stats

import (
	"os"
	"testing"

	notenoughupdates "skycrypt/src/NotEnoughUpdates"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// Needs a NEU checkout, like TestActivePetStatsMatchesGetPets.
func TestBestiaryFamilyKills(t *testing.T) {
	root := os.Getenv("NEU_REPO_ROOT")
	if root == "" {
		t.Skip("NEU_REPO_ROOT not set")
	}
	t.Chdir(root)
	if err := notenoughupdates.ParseNEURepository(); err != nil {
		t.Fatal(err)
	}

	member := &skycrypttypes.Member{Bestiary: &skycrypttypes.Bestiary{Kills: map[string]int{"watcher_summon_undead_1": 3, "master_watcher_summon_undead_2": 4}}}
	if kills := GetBestiaryFamily(member, "Undead").Kills; kills != 7 {
		t.Errorf("blood mob kills = %d, want 7", kills)
	}
}
