package stats

import (
	"encoding/json"
	"testing"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// Lists built in map order made every rebuild of an unchanged profile a new response with a new ETag, so browsers
// never got a 304, and shuffled the page.
func TestSameProfileBuildsTheSameLists(t *testing.T) {
	member := &skycrypttypes.Member{GlaciteTunnels: &skycrypttypes.GlaciteData{}}
	member.PlayerStats.Kills = map[string]float64{"zombie": 5, "skeleton": 5, "spider": 9, "enderman": 5, "wolf": 1}
	member.PlayerStats.Deaths = map[string]float64{"void": 2, "fall": 2, "zombie": 2}
	member.CrimsonIsle.Kuudra = map[string]int{"none": 7, "hot": 3, "infernal": 1}
	member.Forge.ForgeProcesses.Forge = map[string]skycrypttypes.ForgeProcess{
		"1": {Id: "REFINED_MITHRIL", Slot: 1}, "2": {Id: "REFINED_DIAMOND", Slot: 2}, "3": {Id: "REFINED_TITANIUM", Slot: 3},
	}
	profile := &skycrypttypes.Profile{Members: map[string]skycrypttypes.Member{}}

	build := func() string {
		body, err := json.Marshal([]any{
			getEssence(member), getKills(member), getForge(member), getGlaciteTunnels(member), GetCrimsonIsle(member),
			getTrophyFish(member), getBossCollections(member), GetMinions(profile),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	want := build()
	for range 20 {
		if got := build(); got != want {
			t.Fatal("the same profile built different output")
		}
	}

	kills := getKills(member).Kills
	if kills[0].Amount != 9 || kills[len(kills)-1].Amount != 1 {
		t.Errorf("kills are not sorted by amount: %+v", kills)
	}
}

// Hypixel calls the basic Kuudra tier "none"; it was looked up as "basic" and always showed 0.
func TestBossCollectionCountsBasicKuudra(t *testing.T) {
	member := &skycrypttypes.Member{}
	member.CrimsonIsle.Kuudra = map[string]int{"none": 7, "infernal": 2}
	bosses := getBossCollections(member).Items
	amounts := bosses[len(bosses)-1].Amounts
	if first := amounts[0]; first.Username != "Basic" || first.Amount != 7 {
		t.Errorf("first tier = %+v, want 7 Basic completions", first)
	}
	if last := amounts[len(amounts)-1]; last.Username != "Infernal" || last.Amount != 2 {
		t.Errorf("last tier = %+v, want 2 Infernal completions", last)
	}
}
