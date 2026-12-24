package stats

import (
	"testing"

	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// Hypixel leaves out a member's "profile" object for some players, which used to panic the embed.
func TestGetEmbedDataWithoutProfileData(t *testing.T) {
	balance := 100.0
	profile := &skycrypttypes.Profile{Banking: &skycrypttypes.Banking{Balance: &balance}}
	member := &skycrypttypes.Member{}

	embed := GetEmbedData(&models.MowojangResponse{Name: "Player"}, &skycrypttypes.Player{}, member, profile, map[string]float64{})

	if embed.Joined != 0 {
		t.Errorf("Joined = %d, want 0", embed.Joined)
	}
	if embed.Bank != balance {
		t.Errorf("Bank = %v, want %v", embed.Bank, balance)
	}
}
