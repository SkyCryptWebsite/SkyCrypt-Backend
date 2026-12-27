package routes

import (
	"context"
	"skycrypt/src/api"
	"skycrypt/src/models"
	"skycrypt/src/stats"
	"skycrypt/src/utility"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	"golang.org/x/sync/errgroup"
)

// profileData is what the profile endpoints load from Hypixel for one player and profile.
type profileData struct {
	Mowojang *models.MowojangResponse
	Profiles *models.HypixelProfilesResponse
	Profile  *skycrypttypes.Profile
	// Player is only set when loaded with player: true.
	Player *skycrypttypes.Player
	// Museums maps member UUIDs to their museum, and is only set when loaded with museum: true.
	Museums map[string]*skycrypttypes.Museum
}

type profileParts struct {
	player bool
	museum bool
	// name looks up the display name of a player given as a bare UUID (Name unset) alongside the fetch.
	name bool
}

// memberUUID returns the UUID that a profile's members are listed under, for a UUID in any spelling or a username.
func memberUUID(ctx context.Context, player string) (string, error) {
	uuid := strings.ReplaceAll(strings.ToLower(player), "-", "")
	if utility.IsUUID(uuid) {
		return uuid, nil
	}
	uuid, err := api.GetUUIDContext(ctx, player)
	if err != nil {
		return "", loadError("Failed to resolve player", err)
	}
	return uuid, nil
}

// Member returns a copy of the requested player's member data. Hypixel leaves out the "profile" object of some
// players; they get an empty one.
func (d *profileData) Member() *skycrypttypes.Member {
	member := d.Profile.Members[d.Mowojang.UUID]
	if member.Profile == nil {
		member.Profile = &skycrypttypes.ProfileData{}
	}
	return &member
}

// Museum returns the requested player's museum, or nil.
func (d *profileData) Museum() *skycrypttypes.Museum {
	return d.Museums[d.Mowojang.UUID]
}

// loadProfileData fetches the profile for an already resolved player, along with the parts asked for, in parallel.
// An empty profileId means the selected profile. When the museum is wanted it starts before the profile is known
// where it can: straight away for a profile UUID, or from the last selected profile otherwise.
func loadProfileData(ctx context.Context, mowojang *models.MowojangResponse, profileId string, parts profileParts) (*profileData, error) {
	data := &profileData{Mowojang: mowojang}
	uuid := mowojang.UUID
	isProfileUUID := utility.IsUUID(profileId)
	g, groupCtx := errgroup.WithContext(ctx)

	var resolveErr error
	resolved := make(chan struct{})
	// The name from Hypixel's player data, used when no identity is cached. The mowojang mirror fails or answers in
	// about a second for most players it hasn't seen, and the Mojang fallback is often rate limited, so this lookup
	// was most of a cold embed's time.
	nameFromPlayer := false
	if parts.name && mowojang.Name == "" {
		if cached, ok := api.CachedPlayerContext(ctx, uuid); ok {
			data.Mowojang = cached
			parts.name = false
		} else if parts.player {
			nameFromPlayer = true
		}
	}
	if parts.name && mowojang.Name == "" && !nameFromPlayer {
		go func() {
			defer close(resolved)
			player, err := api.ResolvePlayerContext(ctx, uuid)
			if err != nil {
				resolveErr = failedTo("Failed to resolve player", err)
				return
			}
			data.Mowojang = player
		}()
	} else {
		close(resolved)
	}

	type museumResult struct {
		profileID string
		museum    map[string]*skycrypttypes.Museum
		err       error
	}
	var selectedMuseumCh chan museumResult

	if parts.museum && isProfileUUID {
		g.Go(func() error {
			var err error
			data.Museums, err = api.GetMuseumContext(groupCtx, profileId)
			return err
		})
	}

	if parts.museum && profileId == "" {
		if cachedProfileID := getCachedSelectedProfileID(ctx, uuid); cachedProfileID != "" {
			selectedMuseumCh = make(chan museumResult, 1)
			g.Go(func() error {
				museum, err := api.GetMuseumContext(groupCtx, cachedProfileID)
				selectedMuseumCh <- museumResult{profileID: cachedProfileID, museum: museum, err: err}
				return nil
			})
		}
	}

	if parts.player {
		g.Go(func() error {
			var err error
			data.Player, err = api.GetPlayerContext(groupCtx, uuid)
			return err
		})
	}

	g.Go(func() error {
		var err error
		data.Profiles, err = api.GetProfilesContext(groupCtx, uuid)
		if err != nil {
			return err
		}

		data.Profile, err = stats.GetProfile(data.Profiles, profileId)
		if err != nil {
			return err
		}
		if profileId == "" {
			cacheSelectedProfileID(groupCtx, uuid, data.Profile.ProfileID)
		}

		if !parts.museum || isProfileUUID {
			return nil
		}
		if selectedMuseumCh != nil {
			result := <-selectedMuseumCh
			if result.err == nil && result.profileID == data.Profile.ProfileID {
				data.Museums = result.museum
				return nil
			}
		}
		data.Museums, err = api.GetMuseumContext(groupCtx, data.Profile.ProfileID)
		return err
	})

	err := g.Wait()
	<-resolved
	if nameFromPlayer && err == nil {
		if data.Player.DisplayName != "" {
			data.Mowojang = &models.MowojangResponse{UUID: uuid, Name: data.Player.DisplayName}
		} else if player, lookupErr := api.ResolvePlayerContext(ctx, uuid); lookupErr != nil {
			resolveErr = failedTo("Failed to resolve player", lookupErr)
		} else {
			data.Mowojang = player
		}
	}
	// A failed lookup wins, as it did when the lookup ran before the fetch.
	if resolveErr != nil {
		return nil, resolveErr
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}
