package stats

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"skycrypt/src/api"
	"skycrypt/src/constants"
	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// The parsed profiles are shared between requests, and callers fill in fields (Banking, CommunityUpgrades), so
// every branch must hand out a copy.
func TestGetProfileNeverReturnsTheCachedProfile(t *testing.T) {
	profiles := &models.HypixelProfilesResponse{Profiles: []skycrypttypes.Profile{{ProfileID: "a", CuteName: "Apple"}}}

	for _, id := range []string{"", "a", "apple"} {
		profile, err := GetProfile(profiles, id)
		if err != nil {
			t.Fatal(err)
		}
		profile.Banking = &skycrypttypes.Banking{}
		if profiles.Profiles[0].Banking != nil {
			t.Fatalf("GetProfile(%q) returned the cached profile itself", id)
		}
	}
}

// A member whose name the caller already has is listed under it without a lookup.
func TestFormatMembersUsesKnownPlayer(t *testing.T) {
	uuid := "0123456789abcdef0123456789abcdef"
	profile := &skycrypttypes.Profile{ProfileID: "p", CuteName: "Apple", Members: map[string]skycrypttypes.Member{uuid: {}}}

	members, err := FormatMembersContext(t.Context(), profile, &models.MowojangResponse{UUID: uuid, Name: "Known"})
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 1 || members[0].Name != "Known" || members[0].UUID != uuid {
		t.Fatalf("members = %+v", members)
	}
}

// A frontend request lists a member nobody has looked up yet without a name, and that response must not be cached.
func TestFormatMembersDefersNames(t *testing.T) {
	known, other := "0123456789abcdef0123456789abcdef", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb01"
	profile := &skycrypttypes.Profile{ProfileID: "p", Members: map[string]skycrypttypes.Member{known: {}, other: {}}}

	ctx := api.WithRequestState(t.Context(), &api.RequestState{DeferNames: true})
	members, err := FormatMembersContext(ctx, profile, &models.MowojangResponse{UUID: known, Name: "Known"})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, member := range members {
		names[member.UUID] = member.Name
	}
	if name, listed := names[other]; !listed || name != "" || names[known] != "Known" {
		t.Fatalf("names = %v", names)
	}
	if !api.ServedStale(ctx) {
		t.Fatal("a response with a name missing must not be cached")
	}
}

// Set once for the whole package: the name lookups run on after a test ends, so swapping the client back is a race.
func init() { api.HTTPClient = &http.Client{Transport: failingTransport{}} }

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("offline")
}

// Contributors say who they are by UUID while their name is missing, and only then.
func TestCollectionAmountsOfPendingNames(t *testing.T) {
	original := constants.Collections()
	t.Cleanup(func() { constants.SetCollections(original) })
	constants.SetCollections(models.ProcessedHypixelCollection{"FARMING": {Name: "Farming", Collections: []models.ProcessedHypixelCollectionItem{{Id: "WHEAT", Name: "Wheat"}}}})

	profile := &skycrypttypes.Profile{Members: map[string]skycrypttypes.Member{
		"a": {Collections: map[string]int{"WHEAT": 3}},
		"b": {Collections: map[string]int{"WHEAT": 2}},
		"c": {Collections: map[string]int{"WHEAT": 1}},
	}}
	member := profile.Members["a"]
	names := memberUsernameMap([]*models.MemberStats{{UUID: "a", Name: "Ann"}, {UUID: "b"}})
	got := GetCollections(&member, profile, names).Categories["FARMING"].Items[0].Amounts
	want := []models.CollectionCategoryItemAmount{{Username: "Ann", Amount: 3}, {UUID: "b", Amount: 2}, {Username: "Unknown", Amount: 1}}
	if !slices.Equal(got, want) {
		t.Fatalf("amounts = %+v, want %+v", got, want)
	}
}
