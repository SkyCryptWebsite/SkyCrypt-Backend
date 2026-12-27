package routes

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/gofiber/fiber/v3"
)

func TestLeaderboardAdminNeedsTheServerToken(t *testing.T) {
	const player = "/api/internal/leaderboards/hidden/debb9e1f6dcb4f5b83c291fd5388bb56"
	app := fiber.New()
	humaAPI := humafiber.New(app, huma.DefaultConfig("test", "1"))
	registerLeaderboards(humaAPI)
	t.Setenv("DISABLE_SERVER_API_AUTH", "true")

	for _, test := range []struct {
		expected, header, value string
		want                    int
	}{
		{"secret", "X-API-Token", "", fiber.StatusUnauthorized},
		{"secret", "X-API-Token", "wrong", fiber.StatusUnauthorized},
		{"secret", "x-api-key", "secret", fiber.StatusUnauthorized},
		{"", "X-API-Token", "", fiber.StatusUnauthorized},
		// Past the token there is no store in this test.
		{"secret", "X-API-Token", "secret", fiber.StatusServiceUnavailable},
	} {
		t.Setenv("SERVER_API_TOKEN", test.expected)
		for method, path := range map[string]string{"GET": "/api/internal/leaderboards/hidden", "PUT": player, "DELETE": player} {
			request := httptest.NewRequest(method, path, strings.NewReader("{}"))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set(test.header, test.value)
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != test.want {
				t.Errorf("%s with %s %q: status %d, want %d", method, test.header, test.value, response.StatusCode, test.want)
			}
		}
	}

	spec, err := humaAPI.OpenAPI().MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(spec), "/internal/") {
		t.Error("the moderation routes are in the public spec")
	}
}
