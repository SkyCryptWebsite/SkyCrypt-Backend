package stats

import (
	"os"
	"reflect"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/models"
	"testing"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
)

// Needs a NEU checkout (and fetches prices), so it only runs with NEU_REPO_ROOT set to the directory holding
// NotEnoughUpdates-REPO.
func TestActivePetStatsMatchesGetPets(t *testing.T) {
	root := os.Getenv("NEU_REPO_ROOT")
	if root == "" {
		t.Skip("NEU_REPO_ROOT not set")
	}
	t.Chdir(root)
	if err := notenoughupdates.ParseNEURepository(); err != nil {
		t.Fatal(err)
	}

	newMember := func(active ...bool) *skycrypttypes.Member {
		member := &skycrypttypes.Member{Pets: &skycrypttypes.Pets{Pets: []skycrypttypes.Pet{
			{Type: "BEE", Rarity: "RARE", Experience: 50_000, Active: active[0]},
			{Type: "ENDER_DRAGON", Rarity: "EPIC", Experience: 25_000_000, HeldItem: "PET_ITEM_TIER_BOOST", Active: active[1]},
			{Type: "WOLF", Rarity: "LEGENDARY", Experience: 1_000, Active: active[2]},
			{Type: "SHEEP", Rarity: ""},
		}}}
		member.Rift.DeadCats.Montezuma = skycrypttypes.Pet{Type: "FRACTURED_MONTEZUMA_SOUL", Rarity: "EPIC", Active: true}
		return member
	}

	for _, active := range [][]bool{{false, false, false}, {true, false, false}, {false, true, true}} {
		stats, score, ok := getActivePetStats(newMember(active...))
		pets := GetPets(newMember(active...), &skycrypttypes.Profile{})

		var wantStats map[string]float64
		for _, pet := range pets.Pets {
			if pet.Active {
				wantStats = pet.Stats
				break
			}
		}
		if !ok || len(stats) != len(wantStats) || (len(stats) > 0 && !reflect.DeepEqual(stats, wantStats)) {
			t.Errorf("active %v: stats %v, want %v", active, stats, wantStats)
		}
		if !reflect.DeepEqual(score, pets.PetScore) {
			t.Errorf("active %v: score %+v, want %+v", active, score, pets.PetScore)
		}
	}

	if _, _, ok := getActivePetStats(&skycrypttypes.Member{}); ok {
		t.Error("expected no pets")
	}
}

func TestApplyPetRarity(t *testing.T) {
	tests := []struct {
		rarity, heldItem, want string
	}{
		{"SUPREME", "", "SUPREME"},
		{"MYTHIC", "", "MYTHIC"},
		{"EPIC", "PET_ITEM_TIER_BOOST", "LEGENDARY"},
	}
	for _, test := range tests {
		pet := skycrypttypes.Pet{Rarity: test.rarity, HeldItem: test.heldItem}
		applyPetRarity(&pet)
		if pet.Rarity != test.want {
			t.Errorf("%s + %q: rarity %q, want %q", test.rarity, test.heldItem, pet.Rarity, test.want)
		}
	}
}

// Needs a NEU checkout, like TestActivePetStatsMatchesGetPets.
func TestSupremeJerryUsesTheHighestNEURarity(t *testing.T) {
	root := os.Getenv("NEU_REPO_ROOT")
	if root == "" {
		t.Skip("NEU_REPO_ROOT not set")
	}
	t.Chdir(root)
	if err := notenoughupdates.ParseNEURepository(); err != nil {
		t.Fatal(err)
	}

	petCtx := &petProcessingContext{networthService: skyhelpernetworthgo.NewCalculatorService()}
	jerry := func(rarity string) models.ProcessedPet {
		return getProfilePets(&skycrypttypes.Member{}, &[]skycrypttypes.Pet{{Type: "JERRY", Rarity: rarity, Experience: 3_000_000, Active: true}}, petCtx)[0]
	}
	got, want := jerry("SUPREME"), jerry("MYTHIC")
	if got.Rarity != "SUPREME" {
		t.Errorf("rarity = %q, want SUPREME", got.Rarity)
	}
	if len(want.Lore) < 10 {
		t.Fatalf("mythic lore looks empty: %q", want.Lore)
	}
	if !reflect.DeepEqual(got.Lore, want.Lore) || !reflect.DeepEqual(got.Stats, want.Stats) || got.Level != want.Level || got.Texture != want.Texture {
		t.Errorf("supreme = %+v\nwant the mythic lore, stats, level and texture: %+v", got, want)
	}
}

// Needs a NEU checkout, like TestActivePetStatsMatchesGetPets.
func TestTierBoostedPetLevelsAsItsBoostedRarity(t *testing.T) {
	root := os.Getenv("NEU_REPO_ROOT")
	if root == "" {
		t.Skip("NEU_REPO_ROOT not set")
	}
	t.Chdir(root)
	if err := notenoughupdates.ParseNEURepository(); err != nil {
		t.Fatal(err)
	}

	for rarity, boosted := range map[string]string{"COMMON": "UNCOMMON", "UNCOMMON": "RARE", "RARE": "EPIC", "EPIC": "LEGENDARY"} {
		pet := skycrypttypes.Pet{Type: "TIGER", Rarity: rarity, HeldItem: "PET_ITEM_TIER_BOOST", Experience: 3_000_000}
		applyPetRarity(&pet)
		want := getPetLevel(skycrypttypes.Pet{Type: "TIGER", Rarity: boosted, Experience: 3_000_000})
		if got := getPetLevel(pet); got != want {
			t.Errorf("boosted %s: %+v, want %+v", rarity, got, want)
		}
	}
}
