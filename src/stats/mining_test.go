package stats

import (
	"testing"

	"skycrypt/src/constants"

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
