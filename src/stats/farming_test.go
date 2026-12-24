package stats

import (
	"testing"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func TestGetMedalType(t *testing.T) {
	participants := 1000
	for position, want := range map[int]string{20: "diamond", 50: "platinum", 100: "gold", 300: "silver", 600: "bronze", 601: "", 900: ""} {
		contest := &skycrypttypes.JacobContestData{ClaimedPosition: &position, ClaimedParticipants: &participants}
		if medal := getMedalType(contest); medal != want {
			t.Errorf("position %d of %d: medal %q, want %q", position, participants, medal, want)
		}
	}
}
