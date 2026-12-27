package stats

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"slices"
	"testing"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func TestHinaChapterWithoutTasks(t *testing.T) {
	member := &skycrypttypes.Member{}
	member.Foraging.Hina = &skycrypttypes.Hina{}
	if chapter := getHinaChapter(member); chapter.Tier != 0 || chapter.MaxTier == 0 {
		t.Fatalf("chapter = %+v", chapter)
	}
}

func TestGetInventoryUnreadable(t *testing.T) {
	member := &skycrypttypes.Member{Inventory: &skycrypttypes.Inventory{Inventory: skycrypttypes.EncodedItems{Data: "H4sIbroken"}}}
	if items := GetInventories(member, []string{"inventory"})["inventory"]; len(items) != 0 {
		t.Fatalf("items = %v, want none", items)
	}
}

// encodedItems is an inventory with an item for each ID, the way Hypixel sends it.
func encodedItems(t *testing.T, ids ...string) skycrypttypes.EncodedItems {
	t.Helper()
	name := func(tag byte, name string) string { return string([]byte{tag, 0, byte(len(name))}) + name }
	nbt := name(10, "") + name(9, "i") + string([]byte{10, 0, 0, 0, byte(len(ids))})
	for _, id := range ids {
		nbt += name(10, "tag") + name(10, "ExtraAttributes") + name(8, "id") + string([]byte{0, byte(len(id))}) + id + "\x00\x00\x00"
	}
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	if _, err := writer.Write([]byte(nbt + "\x00")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return skycrypttypes.EncodedItems{Data: base64.StdEncoding.EncodeToString(zipped.Bytes())}
}

func TestCrashingItemOnlyLosesItsPrice(t *testing.T) {
	decoded := decodeOneByOne(map[string]skycrypttypes.EncodedItems{
		"inventory":  encodedItems(t, "FINE", "CRASHES", "ALSO_FINE"),
		"enderchest": {Data: "H4sIbroken"},
	}, func(item *skycrypttypes.Item) float64 {
		if item.Tag.ExtraAttributes.Id == "CRASHES" {
			panic("odd item")
		}
		return 5
	})

	var prices []float64
	for _, item := range decoded["inventory"] {
		prices = append(prices, item.Price)
	}
	if !slices.Equal(prices, []float64{5, 0, 5}) {
		t.Errorf("prices = %v", prices)
	}
	if items, ok := decoded["enderchest"]; !ok || items == nil || len(items) != 0 {
		t.Errorf("unreadable inventory = %v, want an empty one", items)
	}
}
