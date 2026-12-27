package routes

import (
	"testing"

	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// Hypixel leaves out a member's "profile" object for some players, and the builders read through it.
func TestMemberWithoutProfileObject(t *testing.T) {
	data := &profileData{
		Mowojang: &models.MowojangResponse{UUID: "uuid"},
		Profile:  &skycrypttypes.Profile{Members: map[string]skycrypttypes.Member{"uuid": {}}},
	}
	if data.Member().Profile == nil {
		t.Fatal("Member() has no profile object")
	}
	if data.Profile.Members["uuid"].Profile != nil {
		t.Fatal("Member() changed the shared profile")
	}
}
