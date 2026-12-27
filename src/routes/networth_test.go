package routes

import (
	"testing"

	"skycrypt/src/models"
	"skycrypt/src/stats"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func TestHiddenInventoryNetworth(t *testing.T) {
	sacksOnly := &skycrypttypes.Member{Inventory: &skycrypttypes.Inventory{}}
	sacksOnly.Inventory.BagContents.SacksBag.Data = "x"
	shared := &skycrypttypes.Member{Inventory: &skycrypttypes.Inventory{Inventory: skycrypttypes.EncodedItems{Data: "x"}}}
	if stats.HasInventory(&skycrypttypes.Member{}) || stats.HasInventory(sacksOnly) || !stats.HasInventory(shared) {
		t.Error("HasInventory is wrong for a member without, with a hidden or with a shared inventory")
	}

	// The flag has to survive the cached body, which /embed reads too.
	totals, err := parseNetworthTotals([]byte(`{"normal":{"networth":5,"noInventory":true},"nonCosmetic":{"networth":4,"noInventory":true}}`))
	if err != nil || totals != (networthTotals{Normal: 5, NonCosmetic: 4, NoInventory: true}) {
		t.Errorf("totals = %+v, err = %v", totals, err)
	}
}

func TestEmbedLeavesOutHiddenNetworth(t *testing.T) {
	embed := func(networth *models.EmbedNetworth) *models.EmbedData {
		return stats.GetEmbedData(&models.MowojangResponse{}, &skycrypttypes.Player{},
			&skycrypttypes.Member{Profile: &skycrypttypes.ProfileData{}}, &skycrypttypes.Profile{}, networth)
	}
	if got := embed(nil).Networth; got != nil {
		t.Errorf("networth = %+v, want none", got)
	}
	if got := embed(&models.EmbedNetworth{Normal: 1.26, NonCosmetic: 1}).Networth; got == nil || *got != (models.EmbedNetworth{Normal: 1.3, NonCosmetic: 1}) {
		t.Errorf("networth = %+v, want it rounded", got)
	}
}
