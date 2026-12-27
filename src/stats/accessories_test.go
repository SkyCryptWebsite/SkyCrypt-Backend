package stats

import (
	"skycrypt/src/models"
	"testing"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func accessoryFixture() []models.InsertAccessory {
	accessory := func(id, rarity, name string, inactive bool, lore ...string) models.InsertAccessory {
		a := models.InsertAccessory{Id: id, Rarity: rarity, IsInactive: inactive}
		a.DisplayName = name
		// Spare capacity, as real lore often has, so appends share backing arrays the way they do in production.
		a.Lore = append(make([]string, 0, len(lore)+4), lore...)
		return a
	}
	return []models.InsertAccessory{
		accessory("WOLF_TALISMAN", "common", "Wolf Talisman", false, "§7Obtained: x"),
		accessory("WOLF_RING", "rare", "Wolf Ring", false, "§7Item Value: 5"),
		accessory("WOLF_RING", "uncommon", "Wolf Ring", false),
		accessory("WOLF_RING", "rare", "Wolf Ring", true, "", "§7Inactive: §cFound in Inventory"),
		accessory("CAMPFIRE_TALISMAN_1", "common", "Campfire 1", false),
		accessory("CAMPFIRE_TALISMAN_3", "uncommon", "Campfire 3", false, "§7Obtained: y"),
		accessory("CAMPFIRE_TALISMAN_2", "uncommon", "Campfire 2", true, "", "§7Inactive: §cFound in Backpack"),
		accessory("CANDY_TALISMAN", "common", "Candy Talisman", false),
		accessory("CANDY_ARTIFACT", "rare", "Candy Artifact", false),
		accessory("CANDY_RING", "uncommon", "Candy Ring", true, "", "§7Inactive: §cFound in Enderchest"),
		accessory("CANDY_RELIC", "epic", "Candy Relic", true, "", "§7Inactive: §cFound in Inventory"),
		accessory("HEGEMONY_ARTIFACT", "legendary", "Hegemony", false, "§7Item Value: 9", "§7Obtained: z"),
		accessory("HEGEMONY_ARTIFACT", "legendary", "Hegemony", false),
	}
}

func TestMarkInactiveAccessories(t *testing.T) {
	accessories := accessoryFixture()
	markInactiveAccessories(accessories)

	inactive := map[int]string{
		0:  "Upgraded to Wolf Ring",
		2:  "Lower rarity duplicate of Wolf Ring",
		3:  "Found in Inventory",
		4:  "Lower rarity duplicate of Campfire 3",
		6:  "Found in Backpack",
		7:  "Upgraded to Candy Artifact",
		9:  "Found in Enderchest",
		10: "Found in Inventory",
		12: "Duplicate of Hegemony",
	}
	for i, accessory := range accessories {
		reason, want := inactive[i]
		if accessory.IsInactive != want {
			t.Errorf("%d %s: inactive = %v, want %v", i, accessory.Id, accessory.IsInactive, want)
		}
		if got := loreContains(accessory.Lore, "§7Inactive:"); got != want || want && !loreContains(accessory.Lore, reason) {
			t.Errorf("%d %s: lore = %q, want %q", i, accessory.Id, accessory.Lore, reason)
		}
	}
}

// The second of three copies used to become active again.
func TestOneOfThreeCopiesCounts(t *testing.T) {
	ring := func(rarity string) models.InsertAccessory {
		return models.InsertAccessory{Id: "WOLF_RING", Rarity: rarity}
	}
	accessories := []models.InsertAccessory{ring("rare"), ring("rare"), ring("uncommon")}
	markInactiveAccessories(accessories)
	if accessories[0].IsInactive || !accessories[1].IsInactive || !accessories[2].IsInactive {
		t.Fatalf("accessories = %+v", accessories)
	}
}

// Backpacks are processed as "backpack_<n>", so their accessories used to be skipped.
func TestGetAccessoriesListsBackpackAccessoriesAsInactive(t *testing.T) {
	item := models.ProcessedItem{Categories: []string{"accessory"}, Rarity: "common"}
	item.Tag = &skycrypttypes.Tag{ExtraAttributes: &skycrypttypes.ExtraAttributes{Id: "WOLF_TALISMAN"}}

	output := GetAccessories(&skycrypttypes.Member{}, map[string][]models.ProcessedItem{"backpack_3": {item}})
	if len(output.Accessories) != 1 || output.Unique != 0 {
		t.Fatalf("accessories = %d, unique = %d; want one inactive", len(output.Accessories), output.Unique)
	}
	accessory := output.Accessories[0]
	if accessory.IsInactive == nil || !*accessory.IsInactive || !loreContains(accessory.Lore, "Found in Backpack") {
		t.Fatalf("accessory = %+v, want inactive, found in a backpack", accessory)
	}
}
