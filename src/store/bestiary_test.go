package store

import (
	"maps"
	"testing"
)

func TestBestiaryAddsUpLevels(t *testing.T) {
	var m memberJSON
	if err := profileDecoder.Unmarshal([]byte(`{
		"player_stats":{"kills":{"total":5,"zombie":4,"pest_praying_mantis":212},"deaths":{"total":8,"void":7}},
		"bestiary":{"kills":{"zombie_1":10,"zombie_7":5,"goblin_50":2,"goblin_weakling_bow_5":3,"pest_praying_mantis_1":1030,"last_killed_mob":"zombie_7"},
			"deaths":{"zombie_7":1,"necron_1":2}}}`), &m); err != nil {
		t.Fatal(err)
	}
	got, _ := memberStatValues(&m)
	want := map[string]int64{
		"bestiary:kills:zombie": 15, "bestiary:kills:golden_goblin": 2, "bestiary:kills:goblin_weakling_bow": 3, "bestiary:kills:total": 1050,
		"bestiary:deaths:zombie": 1, "bestiary:deaths:necron": 2, "bestiary:deaths:total": 3,
		"pests:praying_mantis": 1030, "pests:total": 1030,
		"kills:total": 5, "deaths:total": 8,
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestBoardKeysOfPublicIDs(t *testing.T) {
	for id, want := range map[string]string{
		"kills:zombie":      "bestiary:kills:zombie",
		"kills:agarimoo_35": "bestiary:kills:agarimoo",
		"deaths:total":      "bestiary:deaths:total",
		"pests:rat_1":       "pests:rat",
		"skill:farming":     "skill:farming",
		"collection:LOG_2":  "collection:LOG_2",
	} {
		if got := BoardKey(id); got != want {
			t.Errorf("BoardKey(%q) = %q, want %q", id, got, want)
		}
	}
	if got := BoardID("bestiary:kills:zombie"); got != "kills:zombie" {
		t.Errorf("BoardID = %q", got)
	}
}
