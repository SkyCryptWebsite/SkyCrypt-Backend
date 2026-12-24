package lib

import (
	"testing"

	"skycrypt/src/models"

	mr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer"
)

func TestArchiveModelPath(t *testing.T) {
	const want = "assets/hypixel_skyblock/models/item/uncategorized/divans_drill.json"
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "model", path: "assets/hypixel_skyblock/models/item/uncategorized/divans_drill.json", want: want},
		{name: "item definition", path: "assets/hypixel_skyblock/items/item/uncategorized/divans_drill.json", want: want},
		{name: "in an overlay", path: "legacy/assets/hypixel_skyblock/items/item/uncategorized/divans_drill.json", want: want},
		{name: "texture", path: "assets/hypixel_skyblock/textures/item/uncategorized/divans_drill.png"},
		{name: "other json", path: "assets/hypixel_skyblock/font/default.json"},
		{name: "directory that only ends in assets", path: "myassets/hypixel_skyblock/models/item/sword.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := archiveModelPath(tt.path); got != tt.want {
				t.Fatalf("archiveModelPath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestItemModelInputsToPreRenderSkipsWhatNeedsNoSecondRender(t *testing.T) {
	const packID = "HYPIXEL_SKYBLOCK_LEGACY"
	drill := "hypixel_skyblock:item/uncategorized/divans_drill"
	items := map[string]models.ProcessedHypixelItem{
		"DIVAN_DRILL":  {SkyblockID: "DIVAN_DRILL", Material: "PRISMARINE_SHARD", ItemModel: drill},
		"RENDERED":     {SkyblockID: "RENDERED", Material: "PAPER", ItemModel: drill},
		"VANILLA":      {SkyblockID: "VANILLA", Material: "PAPER", ItemModel: "minecraft:paper"},
		"NO_MODEL":     {SkyblockID: "NO_MODEL", Material: "PAPER"},
		"NOT_IN_PACKS": {SkyblockID: "NOT_IN_PACKS", Material: "PAPER", ItemModel: "hypixel_skyblock:item/not_a_model"},
	}
	entries := []mr.PreRenderedItem{
		{InputID: "DIVAN_DRILL", Error: "no custom texture"},
		{InputID: "RENDERED", Path: "cache/rendered/skyblock=RENDERED.webp"},
		{InputID: "VANILLA", Error: "no custom texture"},
		{InputID: "NO_MODEL", Error: "no custom texture"},
		{InputID: "NOT_IN_PACKS", Error: "no custom texture"},
		{InputID: "UNKNOWN", Error: "no custom texture"},
	}

	inputs := itemModelInputsToPreRender(entries, []string{packID}, items)
	if len(inputs) != 1 || inputs[0].SkyBlockID != "DIVAN_DRILL" || inputs[0].ItemModel != drill {
		t.Fatalf("inputs = %+v, want only DIVAN_DRILL", inputs)
	}
}
