package stats

import (
	"cmp"
	"context"
	"fmt"
	"skycrypt/src/api"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"skycrypt/src/utility"
	"slices"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func getBossCollections(userProfile *skycrypttypes.Member) models.CollectionCategory {
	bossCollections := []models.CollectionCategoryItem{}

	dungeons := GetFloorCompletions(userProfile)
	var floorItems []models.BossCollectionsFloorData

	for floor, amount := range dungeons.Total {
		if floor == "total" {
			continue
		}

		index, _ := utility.ParseInt(floor)
		boss := constants.BOSS_COLLECTIONS[index-1]
		tier := 0
		for _, t := range boss.Collections {
			if t <= amount {
				tier++
			}
		}

		item := models.CollectionCategoryItem{
			Name:        boss.Name,
			Id:          floor,
			Texture:     fmt.Sprintf("%s%s", utility.GetDomain(), boss.Texture),
			Amount:      amount,
			TotalAmount: amount,
			Tier:        tier,
			MaxTier:     len(boss.Collections),
			Amounts: []models.CollectionCategoryItemAmount{
				{
					Username: "Normal",
					Amount:   dungeons.Normal[floor],
				},
				{
					Username: "Master Mode",
					Amount:   dungeons.Master[floor],
				},
			},
		}

		floorId, _ := utility.ParseInt(floor)
		floorItems = append(floorItems, models.BossCollectionsFloorData{
			FloorId: floorId,
			Item:    item,
		})

	}

	kuudraTier := 0
	KUUDRA_CONSTANTS := constants.BOSS_COLLECTIONS[7]
	kuudraCompletions := GetKuudraCompletions(userProfile)
	for _, t := range KUUDRA_CONSTANTS.Collections {
		if t <= kuudraCompletions {
			kuudraTier++
		}
	}

	kuudraAmounts := []models.CollectionCategoryItemAmount{}
	for _, tier := range constants.KUUDRA_TIER_ORDER {
		kuudraAmounts = append(kuudraAmounts, models.CollectionCategoryItemAmount{
			Username: constants.KUUDRA_TIERS[tier].Name,
			Amount:   userProfile.CrimsonIsle.Kuudra[tier],
		})
	}

	kuudraBoss := models.CollectionCategoryItem{
		Name:        KUUDRA_CONSTANTS.Name,
		Id:          "kuudra",
		Texture:     fmt.Sprintf("%s%s", utility.GetDomain(), KUUDRA_CONSTANTS.Texture),
		Amount:      kuudraCompletions,
		TotalAmount: kuudraCompletions,
		Tier:        kuudraTier,
		MaxTier:     len(KUUDRA_CONSTANTS.Collections),
		Amounts:     kuudraAmounts,
	}

	floorItems = append(floorItems, models.BossCollectionsFloorData{
		FloorId: 8,
		Item:    kuudraBoss,
	})

	utility.SortSlice(floorItems, func(i, j int) bool {
		return floorItems[i].FloorId < floorItems[j].FloorId
	})

	maxedTiers := 0
	for _, fd := range floorItems {
		bossCollections = append(bossCollections, fd.Item)
		if fd.Item.MaxTier == fd.Item.Tier {
			maxedTiers++
		}
	}

	return models.CollectionCategory{
		Name:       "Boss",
		Texture:    fmt.Sprintf("%s/api/item/SKULL_ITEM:1", utility.GetDomain()),
		Items:      bossCollections,
		TotalTiers: len(bossCollections),
		MaxedTiers: maxedTiers,
	}
}

func GetCollections(userProfile *skycrypttypes.Member, profile *skycrypttypes.Profile) *models.CollectionsOutput {
	return GetCollectionsContext(context.Background(), userProfile, profile)
}

func GetCollectionsContext(ctx context.Context, userProfile *skycrypttypes.Member, profile *skycrypttypes.Profile) *models.CollectionsOutput {
	memberIDs := make([]string, 0, len(profile.Members))
	for memberId := range profile.Members {
		memberIDs = append(memberIDs, memberId)
	}
	usernames := api.GetUsernamesContext(ctx, memberIDs)
	return getCollectionsWithUsernames(userProfile, profile, usernames)
}

func getCollectionsWithUsernames(userProfile *skycrypttypes.Member, profile *skycrypttypes.Profile, usernames map[string]string) *models.CollectionsOutput {
	output := &models.CollectionsOutput{
		Categories: map[string]models.CollectionCategory{},
	}

	userCollections := userProfile.Collections
	output.Categories["BOSSES"] = getBossCollections(userProfile)
	for categoryId, categoryData := range constants.Collections() {
		category := models.CollectionCategory{
			Name:    categoryData.Name,
			Texture: categoryData.Texture,
			Items:   []models.CollectionCategoryItem{},
		}

		for _, itemData := range categoryData.Collections {
			amount := userCollections[itemData.Id]

			totalAmount, amounts := 0, []models.CollectionCategoryItemAmount{}
			for memberId, memberData := range profile.Members {
				memberAmount := memberData.Collections[itemData.Id]
				totalAmount += memberAmount
				if memberAmount > 0 {
					username, listed := usernames[memberId]
					uuid := ""
					if !listed {
						username = "Unknown"
					} else if username == "" {
						uuid = memberId
					}
					amounts = append(amounts, models.CollectionCategoryItemAmount{
						UUID:     uuid,
						Username: username,
						Amount:   memberAmount,
					})
				}
			}

			slices.SortFunc(amounts, func(a, b models.CollectionCategoryItemAmount) int {
				return cmp.Or(cmp.Compare(b.Amount, a.Amount), strings.Compare(a.Username, b.Username))
			})

			tier := 0
			for _, tierData := range itemData.Tiers {
				if totalAmount >= tierData.AmountRequired {
					tier = tierData.Tier
				}
			}

			item := models.CollectionCategoryItem{
				Name:        itemData.Name,
				Id:          itemData.Id,
				Texture:     itemData.Texture,
				Amount:      amount,
				TotalAmount: totalAmount,
				Tier:        tier,
				MaxTier:     itemData.MaxTier,
				Amounts:     amounts,
			}

			category.Items = append(category.Items, item)
			category.TotalTiers++
			if item.MaxTier == item.Tier {
				category.MaxedTiers++
			}
		}

		output.TotalCollections += len(category.Items)
		output.MaxedCollections += category.MaxedTiers
		output.Categories[categoryId] = category
	}

	return output
}
