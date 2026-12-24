package stats

import (
	"testing"

	"skycrypt/src/constants"
	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func TestForgeDurationWithQuickForge(t *testing.T) {
	id := "REFINED_DIAMOND"
	full := float64(constants.FORGE[id].Duration)
	if full == 0 {
		t.Fatalf("%s has no forge duration", id)
	}

	member := &skycrypttypes.Member{}
	member.SkillTree.Nodes = map[string]skycrypttypes.SkillTreeNodeData{"mining": {Levels: map[string]int{"quick_forge": 20}}}
	member.Forge.ForgeProcesses.Forge = map[string]skycrypttypes.ForgeProcess{"1": {Id: id, StartTime: 1000}}

	forge := getForge(member)
	if len(forge) != 1 || forge[0].Duration != full*0.7 || forge[0].EndingTime != 1000+int64(full*0.7) {
		t.Fatalf("forge = %+v, want 30%% off %v", forge, full)
	}
}

func TestPowderAmount(t *testing.T) {
	cases := map[string]struct {
		powder, spent int
		want          models.PowderAmount
	}{
		"spent is part of the total":   {powder: 14601232, spent: 12658220, want: models.PowderAmount{Spent: 12658220, Total: 14601232, Available: 1943012}},
		"nothing spent":                {powder: 636431, want: models.PowderAmount{Total: 636431, Available: 636431}},
		"all spent":                    {powder: 100, spent: 100, want: models.PowderAmount{Spent: 100, Total: 100}},
		"old layout holds what's left": {powder: 18076, spent: 189100, want: models.PowderAmount{Spent: 189100, Total: 207176, Available: 18076}},
	}
	for name, test := range cases {
		member := &skycrypttypes.Member{}
		// powder_{type}_total goes negative in Hypixel's data and must not be used.
		member.Mining = skycrypttypes.Mining{
			PowderMithril: test.powder, PowderSpentMithril: test.spent, PowderMithrilTotal: -1,
			PowderGemstone: test.powder, PowderSpentGemstone: test.spent, PowderGemstoneTotal: -1,
			PowderGlacite: test.powder, PowderSpentGlacite: test.spent, PowderGlaciteTotal: -1,
		}
		if got, want := getPowder(member), (models.PowderOutput{Mithril: test.want, Gemstone: test.want, Glacite: test.want}); got != want {
			t.Errorf("%s: powder = %+v, want %+v", name, got, want)
		}
	}
}
