package routes

import (
	"context"
	"skycrypt/src/api"
	"skycrypt/src/models"
	"skycrypt/src/stats"
	"skycrypt/src/store"
	"skycrypt/src/utility"
	"strings"
	"time"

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

// guessTimeout bounds the lookup in guessProfileID. Without a guess the museum waits for the profile.
const guessTimeout = 250 * time.Millisecond

// lookupProfileID is a variable for the tests.
var lookupProfileID = store.LookupProfileID

// guessProfileID returns the ID of the profile a request most likely means before Hypixel's answer says so, or "". A
// profile ID is taken as given; a name such as "Papaya" or the selected profile is what it was last time.
func guessProfileID(ctx context.Context, uuid string, profileId string) string {
	if id, ok := utility.DashedUUID(profileId); ok {
		return id
	}
	ctx, cancel := context.WithTimeout(ctx, guessTimeout)
	defer cancel()
	if profileId == "" {
		if id := getCachedSelectedProfileID(ctx, uuid); id != "" {
			return id
		}
	}
	id, _ := lookupProfileID(ctx, uuid, profileId)
	return id
}

// sameProfileID compares two profile IDs in any spelling.
func sameProfileID(a, b string) bool {
	return strings.EqualFold(strings.ReplaceAll(a, "-", ""), strings.ReplaceAll(b, "-", ""))
}

// loadProfileData fetches the profile for an already resolved player, along with the parts asked for, in parallel.
// An empty profileId means the selected profile. When the museum is wanted, it is fetched alongside the profile for the
// profile this most likely is (see guessProfileID), and again in the rare case that the guess was wrong.
func loadProfileData(ctx context.Context, mowojang *models.MowojangResponse, profileId string, parts profileParts) (*profileData, error) {
	data := &profileData{Mowojang: mowojang}
	uuid := mowojang.UUID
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
		museums map[string]*skycrypttypes.Museum
		err     error
	}
	guessedID := make(chan string, 1)
	guessedMuseum := make(chan museumResult, 1)
	if parts.museum {
		g.Go(func() error {
			id := guessProfileID(groupCtx, uuid, profileId)
			guessedID <- id
			if id != "" {
				museums, err := api.GetMuseumContext(groupCtx, id)
				guessedMuseum <- museumResult{museums: museums, err: err}
			}
			return nil
		})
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

		if !parts.museum {
			return nil
		}
		if id := <-guessedID; id != "" && sameProfileID(id, data.Profile.ProfileID) {
			result := <-guessedMuseum
			data.Museums = result.museums
			return result.err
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
