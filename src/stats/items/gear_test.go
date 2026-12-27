package stats

import (
	"testing"

	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func TestActiveWeaponIsBestInInventory(t *testing.T) {
	weapon := func(name, rarity, category, source string, index int) models.ProcessedItem {
		return models.ProcessedItem{DisplayName: name, Rarity: rarity, Categories: []string{"weapon", category}, Source: source, ItemIndex: index}
	}
	for name, test := range map[string]struct {
		items []models.ProcessedItem
		want  string
	}{
		"best in the inventory, not in a backpack": {[]models.ProcessedItem{
			weapon("common bow", "common", "bow", "inventory", 30),
			weapon("legendary sword", "legendary", "sword", "inventory", 0),
			weapon("mythic sword", "mythic", "sword", "backpack", 20),
		}, "legendary sword"},
		"only a bow": {[]models.ProcessedItem{weapon("legendary bow", "legendary", "bow", "inventory", 3)}, "legendary bow"},
	} {
		got := GetWeapons(test.items).HighestPriorityWeapon
		if got == nil || got.DisplayName != test.want {
			t.Errorf("%s: got %+v, want %s", name, got, test.want)
		}
	}
	if got := GetWeapons([]models.ProcessedItem{weapon("stored", "mythic", "sword", "backpack", 0)}).HighestPriorityWeapon; got != nil {
		t.Errorf("weapon outside the inventory is active: %+v", got)
	}
}

func TestSingleArmorPieceNamesTheSet(t *testing.T) {
	boots := models.ProcessedItem{DisplayName: "§6Farmer Boots §c✪", Rarity: "legendary"}
	boots.Tag = &skycrypttypes.Tag{ExtraAttributes: &skycrypttypes.ExtraAttributes{Id: "FARMER_BOOTS"}}

	got := GetArmor([]models.ProcessedItem{boots, {}, {}, {}})
	if got.SetName == nil || *got.SetName != "Farmer Boots" || *got.SetRarity != "legendary" {
		t.Fatalf("set = %v %v", got.SetName, got.SetRarity)
	}
	if len(got.Armor) != 4 || got.Armor[3].DisplayName != boots.DisplayName {
		t.Fatalf("armor = %+v", got.Armor)
	}
}
