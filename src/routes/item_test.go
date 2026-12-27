package routes

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/gofiber/fiber/v3"
)

func TestUnknownItemIsNotFound(t *testing.T) {
	app := fiber.New()
	registerItem(humafiber.New(app, huma.DefaultConfig("test", "1")))

	for _, path := range []string{"/api/item/NOT_A_REAL_ITEM", "/api/item/NOT_A_REAL_ITEM/resolve"} {
		response, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatal(err)
		}
		var got APIError
		if err := json.NewDecoder(response.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != fiber.StatusNotFound || got.Code != codeTextureNotFound {
			t.Errorf("%s: status %d, code %q", path, response.StatusCode, got.Code)
		}
		if cache := response.Header.Get(fiber.HeaderCacheControl); cache != "private, no-cache" {
			t.Errorf("%s: Cache-Control = %q", path, cache)
		}
	}
}
