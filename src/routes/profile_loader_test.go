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

func TestMemberUUIDSpellings(t *testing.T) {
	const want = "4855c53ee4fb4100997600a92fc50984"
	for _, given := range []string{want, "4855C53EE4FB4100997600A92FC50984", "4855c53e-e4fb-4100-9976-00a92fc50984"} {
		if got, err := memberUUID(t.Context(), given); err != nil || got != want {
			t.Errorf("memberUUID(%q) = %q, %v", given, got, err)
		}
	}
}
