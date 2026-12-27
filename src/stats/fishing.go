package stats

import (
	"fmt"
	"maps"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	statsItems "skycrypt/src/stats/items"
	"skycrypt/src/utility"
	"slices"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func getTrophyFishProgress(userProfile *skycrypttypes.Member) []models.TrophyFishProgress {
	if len(userProfile.TrophyFish.Rewards) == 0 {
		return nil
	}
	output := []models.TrophyFishProgress{}
	for _, tier := range constants.TROPHY_FISH_TIERS {
		count := 0
		for key := range userProfile.TrophyFish.Extra {
			if len(key) > len(tier)+1 && key[len(key)-len(tier):] == tier {
				count++
			}
		}
		output = append(output, models.TrophyFishProgress{
			Tier:   tier,
			Caught: count,
			Total:  18,
		})
	}
	return output
}

func getTrophyFish(userProfile *skycrypttypes.Member) models.TrophyFishOutput {
	output := []models.TrophyFish{}
	for _, id := range slices.Sorted(maps.Keys(constants.TROPHY_FISH)) {
		data := constants.TROPHY_FISH[id]
		tf := models.TrophyFish{
			Id:          id,
			Name:        data.DisplayName,
			Description: data.Description,
		}

		for tierId := range data.Textures {
			key := strings.ToLower(id) + "_" + tierId
			count := 0
			if val, ok := userProfile.TrophyFish.Extra[key]; ok {
				count = val
			}

			switch tierId {
			case "bronze":
				tf.Bronze = count
			case "silver":
				tf.Silver = count
			case "gold":
				tf.Gold = count
			case "diamond":
				tf.Diamond = count
			}
		}

		highestTier := "bronze"
		for _, tier := range constants.TROPHY_FISH_TIERS {
			key := strings.ToLower(id) + "_" + tier
			if val, ok := userProfile.TrophyFish.Extra[key]; ok && val > 0 {
				highestTier = tier
			}
		}

		tf.Texture = fmt.Sprintf("%s%s", utility.GetDomain(), data.Textures[highestTier])

		tf.Maxed = highestTier == constants.TROPHY_FISH_TIERS[len(constants.TROPHY_FISH_TIERS)-1]
		output = append(output, tf)
	}

	totalCaught := userProfile.TrophyFish.TotalCaught
	stageName := "Bronze Hunter"
	stageIdx := min(len(userProfile.TrophyFish.Rewards), len(constants.TROPHY_FISH_STAGES))
	if stageIdx > 0 && stageIdx <= len(constants.TROPHY_FISH_STAGES) {
		stageName = constants.TROPHY_FISH_STAGES[stageIdx-1]
	}

	return models.TrophyFishOutput{
		TotalCaught: totalCaught,
		Stage: models.TrophyFishStage{
			Name:     stageName,
			Progress: getTrophyFishProgress(userProfile),
		},
		TrophyFish: output,
	}
}

func GetFishing(userProfile *skycrypttypes.Member, skillGearItems []models.ProcessedItem) models.FishingOuput {
	kills := killsByMob(userProfile.PlayerStats.Kills)
	return models.FishingOuput{
		ItemsFished:        int(userProfile.PlayerStats.ItemsFished.Total),
		Treasure:           int(userProfile.PlayerStats.ItemsFished.Treasure),
		TreasureLarge:      int(userProfile.PlayerStats.ItemsFished.LargeTreasure),
		SeaCreaturesFished: int(userProfile.PlayerStats.Pets.Milestone.SeaCreaturesKilled),
		ShredderFished:     int(userProfile.PlayerStats.ShredderRod.Fished),
		ShredderBait:       int(userProfile.PlayerStats.ShredderRod.Bait),
		Gear:               statsItems.GetSkillGear("fishing", skillGearItems),
		TrophyFish:         getTrophyFish(userProfile),
		WaterSeaCreatures:  seaCreatureKills(kills, constants.WATER_SEA_CREATURES),
		LavaSeaCreatures:   seaCreatureKills(kills, constants.LAVA_SEA_CREATURES),
	}
}

// killsByMob adds up the kills of each mob. Hypixel counts them under the mob's name, under its name and level
// ("sea_walker_4"), or partly under both.
func killsByMob(kills map[string]float64) map[string]float64 {
	output := make(map[string]float64, len(kills))
	for id, count := range kills {
		switch id {
		case "pond_squid_300": // Plhlegblast. Without the level it would be a Squid.
			id = "pond_squid_2"
		case "pond_squid_2":
		default:
			if name := strings.TrimRight(id, "0123456789"); strings.HasSuffix(name, "_") {
				id = strings.TrimSuffix(name, "_")
			}
		}
		output[id] += count
	}
	return output
}

func seaCreatureKills(kills map[string]float64, ids []string) []models.Kill {
	output := []models.Kill{}
	for _, id := range ids {
		count, exists := kills[id]
		if !exists {
			continue
		}
		name := constants.MOB_NAMES[id]
		if name == "" {
			name = utility.TitleCase(id)
		}
		output = append(output, models.Kill{
			Id:      id,
			Name:    name,
			Texture: fmt.Sprintf("%s/assets/static/sea_creatures/%s.webp", utility.GetDomain(), id),
			Amount:  int(count),
		})
	}
	return output
}
