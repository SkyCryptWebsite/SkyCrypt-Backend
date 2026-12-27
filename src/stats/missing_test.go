package stats

import (
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"testing"
)

func TestOwnedAccessoriesIgnoresRecombobulation(t *testing.T) {
	recombobulated := models.InsertAccessory{Id: "WOLF_RING", Rarity: "rare"}
	recombobulated.Recombobulated = true
	owned := ownedAccessories([]models.InsertAccessory{recombobulated, {Id: "WOLF_RING", Rarity: "common"}})

	for _, rarity := range []string{"common", "uncommon"} {
		if !owned.has("WOLF_RING", rarity, false) {
			t.Errorf("a recombobulated rare ring does not count as %s", rarity)
		}
	}
	if owned.has("WOLF_RING", "rare", false) || !owned.has("WOLF_RING", "rare", true) {
		t.Error("a recombobulated rare ring must count as rare only when rarity is ignored")
	}
	if owned.has("MISSING_ONE", "common", true) {
		t.Error("an accessory the player does not own counts as owned")
	}
}

func TestGetMissingListsUnownedAccessories(t *testing.T) {
	previous := constants.ItemsSnapshot()
	t.Cleanup(func() { constants.SetItems(previous) })
	constants.SetItems(map[string]models.ProcessedHypixelItem{
		"WOLF_TALISMAN":            {SkyblockID: "WOLF_TALISMAN", Category: "accessory", Rarity: "common", Name: "Wolf Talisman"},
		"WOLF_RING":                {SkyblockID: "WOLF_RING", Category: "accessory", Rarity: "rare", Name: "Wolf Ring"},
		"FEATHER_TALISMAN":         {SkyblockID: "FEATHER_TALISMAN", Category: "accessory", Rarity: "common", Name: "Feather Talisman"},
		"POTION_AFFINITY_TALISMAN": {SkyblockID: "POTION_AFFINITY_TALISMAN", Category: "accessory", Rarity: "common", Name: "Potion Affinity Talisman"},
		"NOT_AN_ACCESSORY":         {SkyblockID: "NOT_AN_ACCESSORY", Category: "sword", Rarity: "common"},
	})

	// The wolf ring covers the wolf talisman it upgrades, and the feather talisman is owned.
	owned := []models.InsertAccessory{
		{Id: "WOLF_RING", Rarity: "rare"},
		{Id: "FEATHER_TALISMAN", Rarity: "common"},
	}
	output := getMissing(&owned)

	var ids []string
	for _, item := range append(output.Upgrades, output.Other...) {
		ids = append(ids, item.Id)
	}
	if len(ids) != 1 || ids[0] != "POTION_AFFINITY_TALISMAN" {
		t.Fatalf("missing = %v, want [POTION_AFFINITY_TALISMAN]", ids)
	}
	if item := append(output.Upgrades, output.Other...)[0]; item.Rarity != "common" || item.DisplayName != "Potion Affinity Talisman" {
		t.Fatalf("missing item = %#v", item)
	}
}

func TestAddMissingDataSortsByCoinsPerMagicalPower(t *testing.T) {
	accessories := []models.ProcessedItem{
		{Id: "UNPRICED", Rarity: "mythic"},
		{Id: "PRICEY_COMMON", Rarity: "common"},
		{Id: "CHEAP_PER_MP", Rarity: "legendary"},
		{Id: "CHEAPEST_TOTAL", Rarity: "common"},
	}
	prices := map[string]float64{
		"PRICEY_COMMON":  300_000,
		"CHEAP_PER_MP":   800_000,
		"CHEAPEST_TOTAL": 30_000,
	}
	addMissingDataToTheAccessory(&accessories, prices)

	want := []string{"CHEAPEST_TOTAL", "CHEAP_PER_MP", "PRICEY_COMMON", "UNPRICED"}
	for i, id := range want {
		if accessories[i].Id != id {
			t.Fatalf("order = %v, want %v", accessoryIds(accessories), want)
		}
	}
}

func accessoryIds(items []models.ProcessedItem) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.Id
	}
	return ids
}
