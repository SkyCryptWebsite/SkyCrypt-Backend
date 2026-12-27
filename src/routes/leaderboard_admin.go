package routes

import (
	"context"
	"crypto/subtle"
	"os"
	"skycrypt/src/api"
	"skycrypt/src/models"
	"skycrypt/src/store"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/gofiber/fiber/v3"
)

// registerLeaderboardAdmin adds the moderation routes. They only take SERVER_API_TOKEN, and are left out of the public
// API reference.
func registerLeaderboardAdmin(humaAPI huma.API) {
	admin := func(op huma.Operation) huma.Operation {
		op.Hidden = true
		op.Tags = []string{"Leaderboards"}
		op.Middlewares = append(op.Middlewares, serverTokenMiddleware)
		return op
	}

	huma.Register(humaAPI, admin(huma.Operation{
		OperationID: "listHiddenLeaderboardPlayers",
		Method:      fiber.MethodGet,
		Path:        "/api/internal/leaderboards/hidden",
		Summary:     "List players hidden from leaderboards",
	}), func(ctx context.Context, _ *struct{}) (*bodyOutput[models.LeaderboardHiddenList], error) {
		hidden, err := store.HiddenPlayers(ctx)
		if err != nil {
			return nil, leaderboardError()
		}
		list := models.LeaderboardHiddenList{Hidden: []models.LeaderboardHiddenPlayer{}}
		for _, h := range hidden {
			list.Hidden = append(list.Hidden, models.LeaderboardHiddenPlayer(h))
		}
		return &bodyOutput[models.LeaderboardHiddenList]{Body: list}, nil
	})

	huma.Register(humaAPI, admin(huma.Operation{
		OperationID:   "hideLeaderboardPlayer",
		Method:        fiber.MethodPut,
		Path:          "/api/internal/leaderboards/hidden/{player}",
		Summary:       "Hide a player from every leaderboard",
		DefaultStatus: fiber.StatusNoContent,
	}), func(ctx context.Context, in *struct {
		Player string `path:"player" minLength:"3" maxLength:"36" doc:"Username or UUID"`
		Body   struct {
			Reason string `json:"reason,omitempty" maxLength:"500"`
		}
	}) (*struct{}, error) {
		uuid, err := leaderboardPlayerUUID(ctx, in.Player)
		if err != nil {
			return nil, err
		}
		if err := store.HidePlayer(ctx, uuid, in.Body.Reason); err != nil {
			return nil, leaderboardError()
		}
		return nil, nil
	})

	huma.Register(humaAPI, admin(huma.Operation{
		OperationID:   "unhideLeaderboardPlayer",
		Method:        fiber.MethodDelete,
		Path:          "/api/internal/leaderboards/hidden/{player}",
		Summary:       "Show a hidden player on the leaderboards again",
		DefaultStatus: fiber.StatusNoContent,
	}), func(ctx context.Context, in *struct {
		Player string `path:"player" minLength:"3" maxLength:"36" doc:"Username or UUID"`
	}) (*struct{}, error) {
		uuid, err := leaderboardPlayerUUID(ctx, in.Player)
		if err != nil {
			return nil, err
		}
		if err := store.UnhidePlayer(ctx, uuid); err != nil {
			return nil, leaderboardError()
		}
		return nil, nil
	})
}

// serverTokenMiddleware only lets requests with SERVER_API_TOKEN in X-API-Token in. SkyCrypt API keys don't work here,
// and neither does DISABLE_SERVER_API_AUTH: these routes change what everyone sees.
func serverTokenMiddleware(ctx huma.Context, next func(huma.Context)) {
	c := humafiber.Unwrap(ctx)
	token := strings.TrimSpace(c.Get("X-API-Token"))
	expected := strings.TrimSpace(os.Getenv("SERVER_API_TOKEN"))
	if expected == "" || subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
		apiKeyError(c, fiber.StatusUnauthorized, "INVALID_API_TOKEN", "Invalid X-API-Token.")
		return
	}
	next(huma.WithContext(ctx, api.WithRequestState(ctx.Context(), &api.RequestState{})))
}
