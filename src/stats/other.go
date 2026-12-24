package stats

import (
	"context"
	"fmt"
	"skycrypt/src/api"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"slices"
	"sort"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func GetProfile(profiles *models.HypixelProfilesResponse, profileId ...string) (*skycrypttypes.Profile, error) {
	if len(profiles.Profiles) == 0 {
		return nil, fmt.Errorf("%w: no profiles found", api.ErrProfileNotFound)
	}

	// If profileId is provided, search for it
	if len(profileId) > 0 && profileId[0] != "" {
		targetProfileId := profileId[0]
		for _, profile := range profiles.Profiles {
			if strings.EqualFold(profile.ProfileID, targetProfileId) || strings.EqualFold(profile.CuteName, targetProfileId) {
				return &profile, nil
			}
		}
		return nil, fmt.Errorf("%w: profile with ID %s not found", api.ErrProfileNotFound, targetProfileId)
	}

	// If no profileId provided, return the selected profile or the first profile
	for _, profile := range profiles.Profiles {
		if profile.Selected {
			return &profile, nil
		}
	}

	// A copy, like the selected profile above: profiles is the parsed cache shared between requests, and callers
	// fill in fields such as Banking.
	first := profiles.Profiles[0]
	return &first, nil
}

func FormatProfiles(profiles *models.HypixelProfilesResponse) []*models.ProfilesStats {
	profileStats := make([]*models.ProfilesStats, 0, len(profiles.Profiles))

	for _, profile := range profiles.Profiles {
		gameMode := profile.GameMode
		if gameMode == "" {
			gameMode = "normal"
		}

		profileStats = append(profileStats, &models.ProfilesStats{
			ProfileId: profile.ProfileID,
			CuteName:  profile.CuteName,
			GameMode:  gameMode,
			Selected:  profile.Selected,
		})
	}

	return profileStats
}

func FormatMembers(profile *skycrypttypes.Profile) ([]*models.MemberStats, error) {
	return FormatMembersContext(context.Background(), profile)
}

// FormatMembersContext lists the profile's members with their names. Players in known already have a name and are
// not looked up again.
func FormatMembersContext(ctx context.Context, profile *skycrypttypes.Profile, known ...*models.MowojangResponse) ([]*models.MemberStats, error) {
	memberUUIDs := make([]string, 0, len(profile.Members))
	for memberUUID := range profile.Members {
		if !slices.ContainsFunc(known, func(player *models.MowojangResponse) bool {
			return player != nil && player.Name != "" && player.UUID == memberUUID
		}) {
			memberUUIDs = append(memberUUIDs, memberUUID)
		}
	}
	var resolvedMembers map[string]*models.MowojangResponse
	if api.DefersNames(ctx) {
		var pending []string
		resolvedMembers, pending = api.KnownPlayersContext(ctx, memberUUIDs)
		for _, memberUUID := range pending {
			resolvedMembers[memberUUID] = &models.MowojangResponse{UUID: memberUUID}
		}
		if len(pending) > 0 {
			// The next request gets the names.
			api.SkipCaching(ctx)
		}
	} else {
		resolvedMembers = api.ResolvePlayersContext(ctx, memberUUIDs)
	}
	for _, player := range known {
		if player != nil && player.Name != "" {
			if _, ok := profile.Members[player.UUID]; ok {
				resolvedMembers[player.UUID] = player
			}
		}
	}
	members := make([]*models.MemberStats, 0, len(profile.Members))
	for memberUUID, memberData := range profile.Members {
		mowojang := resolvedMembers[memberUUID]
		if mowojang == nil {
			continue
		}
		members = append(members, &models.MemberStats{
			UUID:      mowojang.UUID,
			CuteName:  profile.CuteName,
			ProfileId: profile.ProfileID,
			Name:      mowojang.Name,
			Removed:   isMemberRemoved(&memberData),
		})
	}

	sort.SliceStable(members, func(i, j int) bool {
		if members[i].Removed && !members[j].Removed {
			return false
		}

		if !members[i].Removed && members[j].Removed {
			return true
		}

		return members[i].Name > members[j].Name
	})

	return members, nil
}

func isMemberRemoved(memberData *skycrypttypes.Member) bool {
	profile := memberData.Profile
	if profile == nil {
		return false
	}
	// Invited but not yet accepted: not a member yet.
	if profile.CoopInvitation != nil && !profile.CoopInvitation.Confirmed {
		return true
	}
	return profile.DeletionNotice != nil && profile.DeletionNotice.Timestamp != 0
}

func GetFairySouls(userProfile *skycrypttypes.Member, gamemode string) *models.FairySouls {
	if gamemode == "" {
		gamemode = "normal"
	}

	total := constants.FAIRY_SOULS[gamemode]
	if total == 0 {
		total = constants.FAIRY_SOULS["normal"]
	}

	if userProfile.FairySouls == nil {
		return &models.FairySouls{
			Found: 0,
			Total: total,
		}
	}

	return &models.FairySouls{
		Found: userProfile.FairySouls.TotalCollected,
		Total: total,
	}

}
