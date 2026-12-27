package store

import (
	"context"
	"testing"
	"time"
)

func TestMergeKeepsNewerValuesFromALaterResponse(t *testing.T) {
	older, newer := time.Unix(1000, 0), time.Unix(2000, 0)
	stored := valueSet{
		"skill:farming":    {value: 500, updatedAt: newer},
		"kills:zombie":     {value: 9, updatedAt: newer},
		"collection:WHEAT": {value: 70, updatedAt: older},
	}

	// A response fetched before the stored one arrives late.
	merged := mergeValues(stored, map[string]int64{"skill:farming": 400, "collection:WHEAT": 80}, nil, older.Add(time.Second), nil)
	if merged["skill:farming"].value != 500 {
		t.Errorf("an older response overwrote farming: %+v", merged["skill:farming"])
	}
	if merged["collection:WHEAT"].value != 80 {
		t.Errorf("a newer value for wheat was dropped: %+v", merged["collection:WHEAT"])
	}
	if _, ok := merged["kills:zombie"]; !ok {
		t.Error("an older response that lacks a key dropped the newer value")
	}
}

func TestMergeKeepsOtherOwnersKeys(t *testing.T) {
	at := time.Unix(1000, 0)
	stored := valueSet{"garden:level": {value: 5, updatedAt: at}, "coop_collection:WHEAT": {value: 1, updatedAt: at}}
	merged := mergeValues(stored, map[string]int64{"coop_collection:WHEAT": 2}, nil, at.Add(time.Hour), isCoopKey)
	if merged["garden:level"].value != 5 || merged["coop_collection:WHEAT"].value != 2 {
		t.Fatalf("merge = %+v", merged)
	}
}

func TestInventoryHiddenWithOnlyTheSacksBag(t *testing.T) {
	for _, c := range []struct {
		name string
		body string
		want bool
	}{
		{"no inventory", `{}`, true},
		{"api off: only the sacks bag", `{"inventory":{"bag_contents":{"sacks_bag":{"type":0,"data":"x"}}}}`, true},
		{"api on", `{"inventory":{"inv_contents":{"type":0,"data":"x"},"bag_contents":{}}}`, false},
	} {
		var m memberJSON
		if err := profileDecoder.Unmarshal([]byte(c.body), &m); err != nil {
			t.Fatal(err)
		}
		if _, hidden := memberStatValues(&m); hidden[hiddenInventory] != c.want {
			t.Errorf("%s: hidden %v, want %v", c.name, hidden[hiddenInventory], c.want)
		}
	}
}

// A member with the inventory API off keeps their stored networth instead of getting one from their sacks bag.
func TestProfileNetworthSkipsHiddenInventories(t *testing.T) {
	object := []byte(`{"members":{"11111111111111111111111111111111":{"inventory":{"bag_contents":{"sacks_bag":{"type":0,"data":""}}},"currencies":{"coin_purse":1000000}}}}`)
	if got, _ := profileNetworth(context.Background(), [16]byte{}, object); len(got) != 0 {
		t.Fatalf("got networth for a hidden inventory: %v", got)
	}
}

// SkyCrypt-Types panics on this value. The caller is a worker without a recover.
func TestProfileNetworthSurvivesPanic(t *testing.T) {
	object := []byte(`{"members":{"m":{"experimentation":{"simon":{"attempts_1":"three"}}}}}`)
	if ranked, snapshot := profileNetworth(context.Background(), [16]byte{1}, object); ranked != nil || snapshot != nil {
		t.Fatalf("networth = %v, %v, want none", ranked, snapshot)
	}
}
