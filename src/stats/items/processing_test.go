package stats

import (
	"bytes"
	"encoding/base64"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/constants"
	"skycrypt/src/lib"
	"skycrypt/src/models"
	"skycrypt/src/utility"
	"strconv"
	"strings"
	"testing"
	"time"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func testSkinValue(hash string) string {
	payload := `{"textures":{"SKIN":{"url":"http://textures.minecraft.net/texture/` + hash + `"}}}`
	return base64.StdEncoding.EncodeToString([]byte(payload))
}

func testDomain() string {
	return utility.GetDomain()
}

func testItem(id int, skyblockID string) *skycrypttypes.Item {
	damage := 0
	return &skycrypttypes.Item{
		ID:     &id,
		Damage: &damage,
		Tag: &skycrypttypes.Tag{
			Display: skycrypttypes.Display{
				Name: "Test Item",
				Lore: []string{"§f§lCOMMON"},
			},
			ExtraAttributes: &skycrypttypes.ExtraAttributes{Id: skyblockID},
		},
	}
}

func TestProcessItemsUsesItemEndpointForNestedItems(t *testing.T) {
	parent := testItem(1, "PARENT_CACHE")
	parent.ContainsItems = []*skycrypttypes.Item{testItem(1, "NESTED_CACHE")}

	processed := ProcessItems([]*skycrypttypes.Item{parent}, "inventory")
	if len(processed) != 1 {
		t.Fatalf("processed length = %d, want 1", len(processed))
	}
	if processed[0].Texture != testDomain()+"/api/item/PARENT_CACHE" {
		t.Fatalf("parent texture = %q", processed[0].Texture)
	}
	if len(processed[0].ContainsItems) != 1 {
		t.Fatalf("nested length = %d, want 1", len(processed[0].ContainsItems))
	}
	if processed[0].ContainsItems[0].Texture != testDomain()+"/api/item/NESTED_CACHE" {
		t.Fatalf("nested texture = %q", processed[0].ContainsItems[0].Texture)
	}
}

func TestProcessItemsTextureOutputsUseItemEndpointAndPotionSpecialCase(t *testing.T) {
	apple := testItem(260, "")
	leatherID := 298
	leather := testItem(leatherID, "")
	leather.Tag.Display.Color = 0x112233
	head := testItem(397, "HEAD_ITEM")
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("head-texture-hash")}},
		},
	}

	processed := ProcessItems([]*skycrypttypes.Item{apple, leather, head}, "inventory")
	if len(processed) != 3 {
		t.Fatalf("processed length = %d, want 3", len(processed))
	}
	if processed[0].Texture != testDomain()+"/api/item/apple" {
		t.Fatalf("apple texture = %q", processed[0].Texture)
	}
	if processed[1].Texture != testDomain()+"/api/item/leather_helmet" {
		t.Fatalf("leather texture = %q", processed[1].Texture)
	}
	if processed[2].Texture != testDomain()+"/api/head/head-texture-hash" {
		t.Fatalf("head texture = %q", processed[2].Texture)
	}
}

func TestProcessItemsUsesHeadEndpointForSkyBlockSkullWithoutCustomTexture(t *testing.T) {
	want := testDomain() + "/api/head/process-skull-hash"
	head := testItem(397, "PROCESS_SKULL_CACHE")
	head.Tag.ItemModel = "minecraft:player_head"
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		ID: "process-skull-id",
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("process-skull-hash")}},
		},
	}

	processed := ProcessItems([]*skycrypttypes.Item{head}, "inventory", []string{"fsr"})
	if len(processed) != 1 {
		t.Fatalf("processed length = %d, want 1", len(processed))
	}
	if processed[0].Texture != want {
		t.Fatalf("skull texture = %q, want %q", processed[0].Texture, want)
	}
}

func TestProcessItemsUsesItemEndpointForNEUOnlySkyBlockSkull(t *testing.T) {
	const skyBlockID = "SOUL_FISH_DIAMOND"
	notenoughupdates.CACHED_NEU_ITEMS.Store(skyBlockID, models.NEUItem{NEUId: skyBlockID})
	t.Cleanup(func() {
		notenoughupdates.CACHED_NEU_ITEMS.Delete(skyBlockID)
	})

	head := testItem(397, skyBlockID)
	head.Tag.ItemModel = "minecraft:player_head"
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("soul-fish-diamond-hash")}},
		},
	}

	processed := ProcessItems([]*skycrypttypes.Item{head}, "inventory", []string{"fsr"})
	want := testDomain() + "/api/item/" + skyBlockID
	if len(processed) != 1 || processed[0].Texture != want {
		t.Fatalf("NEU-only skull texture = %q, want %q", processed[0].Texture, want)
	}
}

func TestProcessItemsUsesHeadEndpointForNEUOnlySkullWithNoPacks(t *testing.T) {
	const skyBlockID = "KUUDRA_INFERNAL_TIER_KEY"
	notenoughupdates.CACHED_NEU_ITEMS.Store(skyBlockID, models.NEUItem{NEUId: skyBlockID})
	t.Cleanup(func() {
		notenoughupdates.CACHED_NEU_ITEMS.Delete(skyBlockID)
	})

	head := testItem(397, skyBlockID)
	head.Tag.ItemModel = "minecraft:player_head"
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("infernal-kuudra-key-hash")}},
		},
	}

	processed := ProcessItems([]*skycrypttypes.Item{head}, "inventory", []string{})
	want := testDomain() + "/api/head/infernal-kuudra-key-hash"
	if len(processed) != 1 || processed[0].Texture != want {
		t.Fatalf("vanilla NEU skull texture = %q, want %q", processed[0].Texture, want)
	}
}

func TestProcessItemsUsesItemEndpointForSkullWithoutUsableTexture(t *testing.T) {
	head := testItem(397, "PROCESS_SKULL_NO_TEXTURE")
	head.Tag.ItemModel = "minecraft:player_head"
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: "not-a-valid-texture"}},
		},
	}
	textureCtx := lib.NewTextureApplyContext([]string{})
	textureCtx.DisableRuntimeRender = true

	processed := processItemsWithStats([]*skycrypttypes.Item{head}, "inventory", map[string]models.NEUItem{}, nil, textureCtx, 0)
	want := testDomain() + "/api/item/PROCESS_SKULL_NO_TEXTURE"
	if len(processed) != 1 || processed[0].Texture != want {
		t.Fatalf("skull texture = %q, want %q", processed[0].Texture, want)
	}
}

func TestProcessItemsUsesHeadEndpointForGenericSkull(t *testing.T) {
	want := testDomain() + "/api/head/generic-skull-hash"
	head := testItem(397, "")
	head.Tag.ItemModel = "minecraft:player_head"
	head.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("generic-skull-hash")}},
		},
	}

	processed := ProcessItems([]*skycrypttypes.Item{head}, "inventory", []string{"fsr"})
	if len(processed) != 1 {
		t.Fatalf("processed length = %d, want 1", len(processed))
	}
	if processed[0].Texture != want {
		t.Fatalf("skull texture = %q, want %q", processed[0].Texture, want)
	}
}

func TestProcessItemsNestedSkullReusesTextureContext(t *testing.T) {
	parent := testItem(1, "PARENT_WITH_SKULL")
	nestedHead := testItem(397, "NESTED_SKULL")
	nestedHead.Tag.ItemModel = "minecraft:player_head"
	nestedHead.Tag.SkullOwner = &skycrypttypes.SkullOwner{
		Properties: skycrypttypes.Properties{
			Textures: []skycrypttypes.Texture{{Value: testSkinValue("nested-skull-hash")}},
		},
	}
	parent.ContainsItems = []*skycrypttypes.Item{nestedHead}
	textureCtx := lib.NewTextureApplyContext([]string{})
	textureCtx.DisableRuntimeRender = true

	processed := processItemsWithStats([]*skycrypttypes.Item{parent}, "inventory", map[string]models.NEUItem{}, nil, textureCtx, 0)
	if len(processed) != 1 || len(processed[0].ContainsItems) != 1 {
		t.Fatalf("processed nested output lengths = %d/%d, want 1/1", len(processed), len(processed[0].ContainsItems))
	}
	if got, want := processed[0].ContainsItems[0].Texture, testDomain()+"/api/head/nested-skull-hash"; got != want {
		t.Fatalf("nested skull texture = %q, want %q", got, want)
	}
	if applied := textureCtx.Stats.CacheHits + textureCtx.Stats.CacheMisses; applied != 1 {
		t.Fatalf("texture applications = %d, want 1 for only the nested skull", applied)
	}
	if textureCtx.Stats.RenderAttempts != 0 {
		t.Fatalf("nested profile processing attempted %d runtime renders", textureCtx.Stats.RenderAttempts)
	}
}

func TestProcessItemsWithStatsCountsNestedItemsAndTextures(t *testing.T) {
	parent := testItem(1, "PARENT_STATS")
	parent.ContainsItems = []*skycrypttypes.Item{testItem(1, "NESTED_STATS")}
	itemStats := NewItemProcessingStats("test", "uuid", "profile", nil)
	processed := ProcessItemsWithNEUCacheAndStats([]*skycrypttypes.Item{parent}, "inventory", map[string]models.NEUItem{}, itemStats)

	if len(processed) != 1 || len(processed[0].ContainsItems) != 1 {
		t.Fatalf("processed nested output lengths = %d/%d, want 1/1", len(processed), len(processed[0].ContainsItems))
	}
	if itemStats.TotalItems != 2 || itemStats.TopLevelItems != 1 || itemStats.NestedItems != 1 || itemStats.ContainerItems != 1 {
		t.Fatalf(
			"item counts total/top/nested/containers = %d/%d/%d/%d, want 2/1/1/1",
			itemStats.TotalItems,
			itemStats.TopLevelItems,
			itemStats.NestedItems,
			itemStats.ContainerItems,
		)
	}
}

func TestProcessItemsWithStatsTracksNEUWikiRouteCache(t *testing.T) {
	items := []*skycrypttypes.Item{
		testItem(1, "WIKI_STATS_MISSING_ITEM"),
		testItem(1, "WIKI_STATS_MISSING_ITEM"),
	}
	itemStats := NewItemProcessingStats("test", "uuid", "profile", nil)
	ProcessItemsWithNEUCacheAndStats(items, "inventory", map[string]models.NEUItem{}, itemStats)

	if itemStats.NEUWikiCacheMisses != 1 || itemStats.NEUWikiCacheHits != 1 {
		t.Fatalf("wiki cache misses/hits = %d/%d, want 1/1", itemStats.NEUWikiCacheMisses, itemStats.NEUWikiCacheHits)
	}
	if itemStats.NEUWikiDuration <= 0 {
		t.Fatal("NEU wiki duration was not recorded")
	}
}

func TestItemProcessingDebugSummaryEnvGate(t *testing.T) {
	itemStats := NewItemProcessingStats("test", "uuid", "profile", nil)
	itemStats.TotalItems = 1

	t.Setenv("ITEM_PROCESSING_DEBUG", "off")
	var disabled bytes.Buffer
	if itemStats.WriteDebugSummary(&disabled, time.Second) {
		t.Fatal("WriteDebugSummary returned true with debug disabled")
	}
	if disabled.Len() != 0 {
		t.Fatalf("disabled debug output = %q, want empty", disabled.String())
	}

	t.Setenv("ITEM_PROCESSING_DEBUG", "summary")
	t.Setenv("ITEM_PROCESSING_DEBUG_SLOW_MS", "0")
	var enabled bytes.Buffer
	if !itemStats.WriteDebugSummary(&enabled, time.Millisecond) {
		t.Fatal("WriteDebugSummary returned false with debug enabled")
	}
	if !strings.Contains(enabled.String(), "[ITEM_PROCESSING_DEBUG]") {
		t.Fatalf("enabled debug output = %q, want item processing tag", enabled.String())
	}
	if !strings.Contains(enabled.String(), "runtime_render_attempts=0") {
		t.Fatalf("enabled debug output = %q, want runtime render counter", enabled.String())
	}
}

func BenchmarkProcessItemsItemEndpoint_1600Items(b *testing.B) {
	items := make([]*skycrypttypes.Item, 1600)
	for i := range items {
		items[i] = testItem(1, "BENCH_PROCESS")
	}

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		processed := ProcessItems(items, "inventory")
		if len(processed) != len(items) {
			b.Fatalf("processed length = %d, want %d", len(processed), len(items))
		}
	}
}

func BenchmarkProcessItemsSkullMisses_1600Items(b *testing.B) {
	items := make([]*skycrypttypes.Item, 1600)
	for index := range items {
		item := testItem(397, "BENCH_SKULL_MISS_"+strconv.Itoa(index))
		item.Tag.ItemModel = "minecraft:player_head"
		item.Tag.SkullOwner = &skycrypttypes.SkullOwner{
			Properties: skycrypttypes.Properties{
				Textures: []skycrypttypes.Texture{{Value: testSkinValue("bench-skull-hash")}},
			},
		}
		items[index] = item
	}
	textureCtx := lib.NewTextureApplyContext([]string{})
	textureCtx.DisableRuntimeRender = true

	b.ReportAllocs()
	b.ResetTimer()
	for iteration := 0; iteration < b.N; iteration++ {
		processed := processItemsWithStats(items, "inventory", map[string]models.NEUItem{}, nil, textureCtx, 0)
		if len(processed) != len(items) {
			b.Fatalf("processed length = %d, want %d", len(processed), len(items))
		}
		if textureCtx.Stats.RenderAttempts != 0 {
			b.Fatalf("profile processing attempted %d runtime renders", textureCtx.Stats.RenderAttempts)
		}
	}
}

func TestArmorColorHidesExotics(t *testing.T) {
	previous := constants.ItemsSnapshot()
	constants.SetItems(map[string]models.ProcessedHypixelItem{"FARM_ARMOR_CHESTPLATE": {Color: "FEFF06"}})
	t.Cleanup(func() { constants.SetItems(previous) })

	tests := []struct {
		name         string
		displayColor int
		leather      bool
		dyeItem      string
		id           string
		hexEnabled   bool
		want         string
	}{
		{"exotic shows the default", 0x123456, true, "", "FARM_ARMOR_CHESTPLATE", false, "#FEFF06"},
		{"bleached shows the default", 0, true, "", "FARM_ARMOR_CHESTPLATE", false, "#FEFF06"},
		{"dyed shows its dye", 0x123456, true, "DYE_AQUAMARINE", "FARM_ARMOR_CHESTPLATE", false, "#123456"},
		{"hex enabled shows its own", 0x123456, true, "", "FARM_ARMOR_CHESTPLATE", true, "#123456"},
		{"bleached with hex enabled has none", 0, true, "", "FARM_ARMOR_CHESTPLATE", true, ""},
		{"no default says hidden", 0x123456, true, "", "LEATHER_CHESTPLATE", false, "§8Hidden (no default color)"},
		{"no default with hex enabled shows its own", 0x123456, true, "", "LEATHER_CHESTPLATE", true, "#123456"},
		{"undyed item with a default color has none", 0, false, "", "FARM_ARMOR_CHESTPLATE", false, ""},
	}
	for _, test := range tests {
		if got := armorColor(test.displayColor, test.leather, test.dyeItem, test.id, test.hexEnabled); got != test.want {
			t.Errorf("%s: armorColor() = %q, want %q", test.name, got, test.want)
		}
	}
}
