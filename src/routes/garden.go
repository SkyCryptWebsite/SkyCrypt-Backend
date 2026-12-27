package routes

import (
	"context"
	"skycrypt/src/api"
	"skycrypt/src/forensics"
	"skycrypt/src/models"
	"skycrypt/src/stats"
	"skycrypt/src/utility"
	"strings"
	"time"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"golang.org/x/sync/errgroup"
)

func registerGarden(humaAPI huma.API) {
	responses := profileErrors(humaAPI, "Unexpected failure.")
	responses["404"] = errorResponse(humaAPI, fiber.StatusNotFound, "GARDEN_NOT_FOUND, PLAYER_NOT_FOUND, or PROFILE_NOT_FOUND: the profile has no garden, or there is no such player or profile. NOT_CACHED: the player isn't cached, and the key lacks the cache-bypass scope.")
	responses["200"] = jsonResponse[models.Garden](humaAPI, "Garden stats returned successfully.")
	huma.Register(humaAPI, requireAPIKey(humaAPI, huma.Operation{
		OperationID: "getGardenStats",
		Method:      fiber.MethodGet,
		Path:        "/api/garden/{uuid}/{profileId}",
		Summary:     "Get garden stats",
		Description: "Returns Garden progression, visitors, crop milestones, composter data, plots, upgrades, and related Garden state for a specific SkyBlock profile.",
		Tags:        []string{"Stats"},
		Responses:   responses,
	}), func(ctx context.Context, in *MemberInput) (*jsonOutput, error) {
		return gardenResponse(ctx, in.UUID, in.ProfileID)
	})
}

func gardenResponse(reqCtx context.Context, uuid string, profileId string) (*jsonOutput, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("handler.Garden")()
	}

	timeNow := time.Now()

	// Members is keyed by the lowercase UUID, and the cache key is lowercased too.
	uuid = strings.ToLower(uuid)
	cacheKey := responseCacheKey("garden", uuid, profileId)
	if cached := cachedJSON(reqCtx, cacheKey); cached != nil {
		return cached, nil
	}

	body, err := sharedResponse(reqCtx, cacheKey, cacheKey, 60*60, func(ctx context.Context) ([]byte, error) {
		return buildGarden(ctx, uuid, profileId)
	})
	if err != nil {
		return nil, buildFailure(err)
	}

	utility.LogVerbose("Returning /api/garden/%s in %s%s", profileId, time.Since(timeNow), cachedTag(reqCtx))

	return jsonBody(reqCtx, cacheKey, body), nil
}

func buildGarden(ctx context.Context, uuid string, profileId string) ([]byte, error) {
	var (
		profiles *models.HypixelProfilesResponse
		profile  *skycrypttypes.Profile
		garden   *skycrypttypes.Garden
	)

	isProfileUUID := utility.IsUUID(profileId)
	g, groupCtx := errgroup.WithContext(ctx)

	if isProfileUUID {
		g.Go(func() error {
			var err error
			garden, err = api.GetGardenContext(groupCtx, profileId)
			return err
		})
	}

	g.Go(func() error {
		var err error
		profiles, err = api.GetProfilesContext(groupCtx, uuid)
		if err != nil {
			return err
		}

		profile, err = stats.GetProfile(profiles, profileId)
		if err != nil {
			return err
		}

		if !isProfileUUID {
			garden, err = api.GetGardenContext(groupCtx, profile.ProfileID)
			return err
		}

		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, failedTo("Failed to fetch data", err)
	}

	userProfileValue := profile.Members[uuid]
	userProfile := &userProfileValue

	output := stats.GetGarden(userProfile, garden)
	return marshalBody(output)
}
