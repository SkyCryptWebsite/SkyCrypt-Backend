package routes

import (
	"context"
	"errors"
	"net/http"
	"skycrypt/src/lib"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
)

type itemTextureResolution struct {
	Texture     string `json:"texture"`
	TexturePack string `json:"texture_pack,omitempty"`
}

type ItemInput struct {
	ItemID string `path:"itemId" doc:"SkyBlock item ID or Minecraft item identifier" example:"ASPECT_OF_THE_END"`
	PacksInput
}

type ResolveInput struct {
	ItemInput
	EnabledPacksQuery string `query:"enabledPacks" doc:"Resource packs to resolve with, in place of the enabledPacks cookie."`
}

func (in *ResolveInput) packs() []string {
	if in.EnabledPacksQuery != "" {
		return lib.NormalizeEnabledPacks(parseEnabledPacks(in.EnabledPacksQuery))
	}
	return in.enabledPacks
}

// itemImageError is a 404 for items without a texture. PacksInput keeps it out of caches: the packs can decide whether
// there is one.
func itemImageError(err error) error {
	if errors.Is(err, lib.ErrTextureNotFound) {
		return NewAPIError(fiber.StatusNotFound, codeTextureNotFound, "No texture matches this item.")
	}
	return NewAPIError(fiber.StatusInternalServerError, codeRenderFailed, "The item texture could not be resolved or rendered.")
}

func registerItem(humaAPI huma.API) {
	responses := errorResponses(humaAPI, map[int]string{
		fiber.StatusNotFound:            "TEXTURE_NOT_FOUND: Item is unknown or has no texture.",
		fiber.StatusInternalServerError: "RENDER_FAILED: Item texture could not be resolved.",
	})
	responses["200"] = &huma.Response{Description: "Texture resolved successfully."}
	huma.Register(humaAPI, huma.Operation{
		OperationID: "resolveItemImage",
		Method:      fiber.MethodGet,
		Path:        "/api/item/{itemId}/resolve",
		Summary:     "Resolve an item texture",
		Description: "Returns the final texture URL and the resource pack that supplied it.",
		Tags:        []string{"Rendering"},
		Responses:   responses,
	}, func(_ context.Context, in *ResolveInput) (*bodyOutput[itemTextureResolution], error) {
		texture, err := lib.ResolveItemTexture(in.ItemID, in.packs())
		if err != nil {
			return nil, itemImageError(err)
		}

		return &bodyOutput[itemTextureResolution]{Body: itemTextureResolution{Texture: texture.Texture, TexturePack: texture.TexturePack}}, nil
	})

	responses = errorResponses(humaAPI, map[int]string{
		fiber.StatusNotFound:            "TEXTURE_NOT_FOUND: Item is unknown or has no texture.",
		fiber.StatusInternalServerError: "RENDER_FAILED: Item image could not be rendered.",
	})
	responses["200"] = imageResponse("Image bytes returned successfully.", "image/png", "image/webp")
	responses["302"] = &huma.Response{
		Description: "Redirects to a canonical rendered asset URL.",
		Headers:     map[string]*huma.Header{"Location": {Description: "The rendered asset URL.", Schema: &huma.Schema{Type: huma.TypeString}}},
	}
	huma.Register(humaAPI, huma.Operation{
		OperationID: "renderItemImage",
		Method:      fiber.MethodGet,
		Path:        "/api/item/{itemId}",
		Summary:     "Render an item",
		Description: "Renders a SkyBlock or Minecraft item as image bytes.\n" +
			"Resource pack preferences supplied by cookie can affect which texture is rendered. Some renderer results redirect to a canonical asset URL.",
		Tags:      []string{"Rendering"},
		Responses: responses,
	}, func(_ context.Context, in *ItemInput) (*imageOutput, error) {
		texture, err := lib.ResolveItemTexture(in.ItemID, in.enabledPacks)
		var textureBytes []byte
		if err == nil {
			textureBytes, err = lib.RenderResolvedItemTexture(texture)
		}
		if err != nil {
			if redirectErr, ok := err.(lib.RedirectError); ok {
				return &imageOutput{Status: fiber.StatusFound, Location: redirectErr.URL}, nil
			}
			return nil, itemImageError(err)
		}

		// Depends on the pack cookie, so browsers may keep it but shared caches may not (Vary: Cookie is set).
		// A fallback is kept briefly so the real render replaces it once it exists.
		cacheControl := "private, max-age=60"
		if lib.IsRenderedItemTexture(texture) {
			cacheControl = "private, max-age=3600"
		}
		// Rendered textures are mostly WebP; send the type the bytes actually have.
		return &imageOutput{Status: fiber.StatusOK, ContentType: http.DetectContentType(textureBytes), CacheControl: cacheControl, Body: textureBytes}, nil
	})
}
