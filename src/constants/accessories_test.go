package constants

import "testing"

func TestExtraAccessoriesAreListed(t *testing.T) {
	extraAccessories = []ExtraAccessory{{ID: "NEW_TALISMAN", Name: "New Talisman", Texture: "/api/head/x", Rarity: "rare"}}
	t.Cleanup(func() { extraAccessories = nil })
	all := buildAllAccessories(nil)
	if want := (Accessory{SkyBlockID: "NEW_TALISMAN", Rarity: "rare", Name: "New Talisman", Texture: "/api/head/x"}); len(all) != 1 || all[0] != want {
		t.Errorf("accessories = %+v, want %+v", all, want)
	}
}
