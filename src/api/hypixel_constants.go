package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"skycrypt/src/constants"
	redis "skycrypt/src/db"
	"skycrypt/src/models"
	"skycrypt/src/store"
	"skycrypt/src/utility"
	"strings"
	"time"

	mbr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer/src/MinecraftBlockRenderer"
	jsoniter "github.com/json-iterator/go"
)

func getSkyBlockItems() ([]models.HypixelItem, error) {
	cachedData, err := redis.Get("skyblock_items")
	if err == nil && cachedData != "" {
		var json = jsoniter.ConfigCompatibleWithStandardLibrary
		var data models.HypixelItemsResponse
		err = json.Unmarshal([]byte(cachedData), &data)
		if err == nil {
			return data.Items, nil
		}
	}

	body, fresh, err := withFallback(context.Background(), "skyblock_items", func() ([]byte, error) {
		return getResourceBody("https://api.hypixel.net/v2/resources/skyblock/items")
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		// Resources aren't tied to a request, so their age isn't reported.
		body, ok := store.LoadResource(ctx, "skyblock_items")
		return body, time.Time{}, ok
	})
	if err != nil {
		return nil, err
	}

	var json = jsoniter.ConfigCompatibleWithStandardLibrary
	var data models.HypixelItemsResponse
	err = json.Unmarshal(body, &data)
	if err != nil {
		return nil, fmt.Errorf("error parsing JSON: %v", err)
	}

	_ = redis.Set("skyblock_items", string(body), 12*60*60) // Cache for 12 hours
	if fresh {
		store.SaveResource(context.Background(), "skyblock_items", body)
	}

	return data.Items, nil
}

func getResourceBody(url string) ([]byte, error) {
	resp, err := HTTPClient.Get(url)
	if err != nil {
		return nil, fmt.Errorf("error making request: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("API returned status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("error reading response: %v", err)
	}

	if len(body) == 0 {
		return nil, fmt.Errorf("received empty response from API")
	}

	return body, nil
}

func GetSkyBlockCollections() (map[string]models.HypixelCollection, error) {
	cachedData, err := redis.Get("skyblock_collections")
	if err == nil && cachedData != "" {
		var json = jsoniter.ConfigCompatibleWithStandardLibrary
		var data models.HypixelCollectionsResponse
		err = json.Unmarshal([]byte(cachedData), &data)
		if err == nil {
			return data.Collections, nil
		}
	}

	body, fresh, err := withFallback(context.Background(), "skyblock_collections", func() ([]byte, error) {
		return getResourceBody("https://api.hypixel.net/v2/resources/skyblock/collections")
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		body, ok := store.LoadResource(ctx, "skyblock_collections")
		return body, time.Time{}, ok
	})
	if err != nil {
		return nil, err
	}

	var json = jsoniter.ConfigCompatibleWithStandardLibrary
	var data models.HypixelCollectionsResponse
	err = json.Unmarshal(body, &data)
	if err != nil {
		return nil, fmt.Errorf("error parsing JSON: %v", err)
	}

	_ = redis.Set("skyblock_collections", string(body), 12*60*60) // Cache for 12 hours
	if fresh {
		store.SaveResource(context.Background(), "skyblock_collections", body)
	}

	return data.Collections, nil
}

func processItems(items *[]models.HypixelItem) map[string]models.ProcessedHypixelItem {
	processed := make(map[string]models.ProcessedHypixelItem)
	for _, item := range *items {
		if item.Rarity == "" {
			item.Rarity = "common"
		}

		texture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), item.SkyBlockID)

		processed[item.SkyBlockID] = models.ProcessedHypixelItem{
			SkyblockID:        item.SkyBlockID,
			Material:          item.Material,
			ItemModel:         item.ItemModel,
			Name:              item.Name,
			ItemId:            mbr.BUKKIT_TO_ID[item.Material],
			Rarity:            strings.ToLower(item.Rarity),
			Damage:            int(item.Damage),
			Texture:           texture,
			TextureId:         utility.GetSkinHash(item.Skin.Value),
			Category:          strings.ToLower(item.Category),
			Origin:            item.Origin,
			RiftTransferrable: item.RiftTransferrable,
			MuseumData:        item.MuseumData,
			Color:             utility.GetHexColor(item.Color),
			GemstoneSlots:     item.GemstoneSlots,
		}
	}

	return processed
}

func processCollections(collections map[string]models.HypixelCollection) models.ProcessedHypixelCollection {
	output := models.ProcessedHypixelCollection{}
	for categoryId, categoryData := range collections {
		category := models.ProcessedHypixelCollectionCategory{
			Name:        categoryData.Name,
			Texture:     fmt.Sprintf("%s%s", utility.GetDomain(), constants.COLLECTION_ICONS[strings.ToLower(categoryId)]),
			Collections: []models.ProcessedHypixelCollectionItem{},
		}

		for collectionId, collectionData := range categoryData.Items {
			baseCollectionID := collectionId
			itemDamage := 0
			if splitIndex := strings.LastIndex(collectionId, ":"); splitIndex > 0 {
				if damage, err := utility.ParseInt(collectionId[splitIndex+1:]); err == nil {
					baseCollectionID = collectionId[:splitIndex]
					itemDamage = damage
				}
			}

			textureID := collectionId
			if numericID := mbr.BUKKIT_TO_ID[strings.ToUpper(baseCollectionID)]; numericID != 0 {
				textureID = mbr.GetVanillaItemId(mbr.ItemModel{
					NumericId:  numericID,
					ItemDamage: itemDamage,
				})
			}

			processedItem := models.ProcessedHypixelCollectionItem{
				Id:      collectionId,
				Name:    collectionData.Name,
				Texture: fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), textureID),
				MaxTier: collectionData.MaxTiers,
				Tiers:   collectionData.Tiers,
			}

			category.Collections = append(category.Collections, processedItem)
		}

		output[categoryId] = category
	}

	return output
}

func LoadSkyBlockItems() error {
	items, err := getSkyBlockItems()
	if err != nil {
		return fmt.Errorf("failed to get SkyBlock items: %v", err)
	}

	constants.SetItems(processItems(&items))

	collections, err := GetSkyBlockCollections()
	if err != nil {
		return fmt.Errorf("failed to get SkyBlock collections: %v", err)
	}

	constants.SetCollections(processCollections(collections))

	return nil
}
