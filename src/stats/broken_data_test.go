package stats

import (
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
	if items := GetInventory(member, "inventory"); len(items) != 0 {
		t.Fatalf("items = %v, want none", items)
	}
}
