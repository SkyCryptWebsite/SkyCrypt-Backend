package routes

import "testing"

func TestMobBoards(t *testing.T) {
	for key, want := range map[string][2]string{
		"bestiary:kills:zealot_enderman": {"kills:zealot_enderman", "Zealot"},
		"bestiary:kills:golden_ghoul":    {"kills:golden_ghoul", "Golden Ghoul"},
		"bestiary:deaths:total":          {"deaths:total", "Total Deaths to Mobs"},
		"pests:rat":                      {"pests:rat", "Rat"},
	} {
		if info, ok := describeBoard(key); !ok || info.ID != want[0] || info.Name != want[1] {
			t.Errorf("%s is %q %q (%v), want %v", key, info.ID, info.Name, ok, want)
		}
	}
	// Left over in records from before the bestiary was used.
	for _, key := range []string{"kills:zombie", "kills:total", "deaths:void", "pests:rat_1"} {
		if _, ok := describeBoard(key); ok {
			t.Errorf("%s is listed", key)
		}
	}
}
