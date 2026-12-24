package stats

import (
	"fmt"
	"maps"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	stats "skycrypt/src/stats/leveling"
	"skycrypt/src/utility"
	"slices"
	"strconv"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func getVisitors(gardenData *skycrypttypes.Garden) models.Visitors {
	VISITOR_RARITIES := notenoughupdates.Constants().Garden.Visitors
	MAX_VISITORS := notenoughupdates.Constants().Garden.MaxVisitors

	visited, completed, unique := 0, 0, map[string]bool{}
	visitors := make(map[string]models.VisitorRarityData, len(gardenData.CommissionData.Visits))
	for visitorId, amount := range gardenData.CommissionData.Visits {
		completed += gardenData.CommissionData.Completed[visitorId]
		unique[visitorId] = true
		visited += amount

		visitorData := visitors[VISITOR_RARITIES[visitorId]]
		if visitorData.MaxUnique == 0 {
			visitorData = models.VisitorRarityData{
				MaxUnique: MAX_VISITORS[VISITOR_RARITIES[visitorId]],
			}
		}

		visitorData.Unique += 1
		visitorData.Visited += amount
		visitorData.Completed += gardenData.CommissionData.Completed[visitorId]

		visitors[VISITOR_RARITIES[visitorId]] = visitorData

	}

	return models.Visitors{
		Visited:        visited,
		Completed:      completed,
		UniqueVisitors: len(unique),
		Visitors:       visitors,
	}
}

func getCropMilestones(gardenData *skycrypttypes.Garden) []models.CropMilestone {
	milestones := make([]models.CropMilestone, 0, len(gardenData.ResourcesCollected))
	for _, cropId := range slices.Sorted(maps.Keys(constants.CROPS)) {
		cropName := constants.CROPS[cropId]
		texture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), constants.CROP_TEXTURES[cropId])

		milestones = append(milestones, models.CropMilestone{
			Name:    cropName,
			Texture: texture,
			Level: stats.GetLevelByXp(int(gardenData.ResourcesCollected[cropId]), &stats.ExtraSkillData{
				Type: fmt.Sprintf("crop_milestone_%s", constants.CROP_TO_ID[cropId]),
			}),
		})
	}

	return milestones
}

func getCropUpgrades(gardenData *skycrypttypes.Garden) []models.CropUpgrade {
	upgrades := make([]models.CropUpgrade, 0, len(gardenData.CropUpgradeLevels))
	for _, cropId := range slices.Sorted(maps.Keys(constants.CROPS)) {
		cropName := constants.CROPS[cropId]
		experience := stats.GetSkillExperience("crop_upgrade", int(gardenData.CropUpgradeLevels[cropId]))
		texture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), constants.CROP_TEXTURES[cropId])

		upgrades = append(upgrades, models.CropUpgrade{
			Name:    cropName,
			Texture: texture,
			Level: stats.GetLevelByXp(experience, &stats.ExtraSkillData{
				Type: "crop_upgrade",
			}),
		})
	}

	return upgrades
}

func getComposter(gardenData *skycrypttypes.Garden) map[string]int {
	output := make(map[string]int, len(gardenData.ComposterData.Upgrades))
	for _, upgrade := range notenoughupdates.Constants().Garden.ComposterUpgrades {
		output[upgrade] = int(gardenData.ComposterData.Upgrades[upgrade])
	}

	return output
}

const (
	// The garden is a 5x5 grid with the barn in the middle; NEU's sorted plots leave the barn out.
	gardenWidth = 5
	barnSlot    = 12
)

func hasAdjacentUnlocked(plots []string, unlocked []string, index int) bool {
	slot := index
	if slot >= barnSlot {
		slot++
	}

	x, y := slot%gardenWidth, slot/gardenWidth
	for _, neighbour := range [][2]int{{x, y - 1}, {x + 1, y}, {x, y + 1}, {x - 1, y}} {
		if neighbour[0] < 0 || neighbour[0] >= gardenWidth || neighbour[1] < 0 {
			continue
		}

		plotIndex := neighbour[1]*gardenWidth + neighbour[0]
		if plotIndex == barnSlot {
			return true
		}
		if plotIndex > barnSlot {
			plotIndex--
		}
		if plotIndex < len(plots) && slices.Contains(unlocked, plots[plotIndex]) {
			return true
		}
	}

	return false
}

func getPlotLayout(gardenData *skycrypttypes.Garden) models.PlotLayout {
	PLOT_LAYOUT := notenoughupdates.Constants().Garden.SortedPlots
	PLOT_NAMES := notenoughupdates.Constants().Garden.Plots

	output := models.PlotLayout{
		Unlocked: len(gardenData.UnlockedPlotsIds),
		Total:    len(PLOT_LAYOUT),
		BarnSkin: "",
		Layout:   make([]models.ProcessedItem, 0, len(PLOT_LAYOUT)),
	}

	for index, plot := range PLOT_LAYOUT {
		// BARN SKIN
		if index == barnSlot {
			item := notenoughupdates.Constants().Garden.BarnSkins[gardenData.SelectedBarnSkin]
			if item == nil {
				item = notenoughupdates.Constants().Garden.BarnSkins["default_1"]
				output.BarnSkin = utility.TitleCase(gardenData.SelectedBarnSkin)
			} else {
				output.BarnSkin = utility.GetRawLore(item.Name)
			}

			texture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), strings.ReplaceAll(item.ItemId, "-", ":"))

			output.Layout = append(output.Layout, models.ProcessedItem{
				DisplayName: item.Name,
				Texture:     texture,
			})
		}

		textureId := "STAINED_GLASS_PANE:14"
		if slices.Contains(gardenData.UnlockedPlotsIds, plot) {
			textureId = "GRASS"
		} else if hasAdjacentUnlocked(PLOT_LAYOUT, gardenData.UnlockedPlotsIds, index) {
			textureId = "WOOD_BUTTON"
		}

		texture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), textureId)

		output.Layout = append(output.Layout, models.ProcessedItem{
			DisplayName: PLOT_NAMES[plot],
			Texture:     texture,
		})

	}

	return output
}

func getGardenUpgradeLevels(gardenData *skycrypttypes.Garden) []models.GardenUpgrade {
	return []models.GardenUpgrade{
		{
			Name:     constants.GARDEN_UPGRADES["growth_speed"].Name,
			Texture:  fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), constants.GARDEN_UPGRADES["growth_speed"].Texture),
			Level:    gardenData.GardenUpgrades["GROWTH_SPEED"],
			MaxLevel: constants.GARDEN_UPGRADES["growth_speed"].MaxLevel,
		},
		{
			Name:     constants.GARDEN_UPGRADES["plot_limit"].Name,
			Texture:  fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), constants.GARDEN_UPGRADES["plot_limit"].Texture),
			Level:    gardenData.GardenUpgrades["PLOT_LIMIT"],
			MaxLevel: constants.GARDEN_UPGRADES["plot_limit"].MaxLevel,
		},
		{
			Name:     constants.GARDEN_UPGRADES["yield"].Name,
			Texture:  fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), constants.GARDEN_UPGRADES["yield"].Texture),
			Level:    gardenData.GardenUpgrades["YIELD"],
			MaxLevel: constants.GARDEN_UPGRADES["yield"].MaxLevel,
		},
	}
}

func getGardenChips(userProfile *skycrypttypes.Member) []models.GardenChip {
	output := []models.GardenChip{}
	if userProfile.PlayerData == nil {
		userProfile.PlayerData = &skycrypttypes.PlayerData{}
	}

	for _, chipId := range constants.GARDEN_CHIPS {
		output = append(output, models.GardenChip{
			Name:     utility.TitleCase(chipId),
			Texture:  fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), fmt.Sprintf("%s_GARDEN_CHIP", chipId)),
			Amount:   userProfile.PlayerData.GardenChips[chipId],
			MaxLevel: constants.MAX_GARDEN_CHIPS,
		})
	}

	return output
}

func getDNAAnalysisMilestone(userProfile *skycrypttypes.Member) models.DNAAnalysisMilestone {
	if userProfile.Objectives == nil {
		return models.DNAAnalysisMilestone{
			Level:    0,
			MaxLevel: constants.MAX_DNA_ANALYSIS_MILESTONE,
		}
	}

	// It goes up to level 6. And you get it from objectives.tutorial by looking for the highest number on strings like dna_analysis_rewardskyblock_xp_1 - dna_analysis_rewardskyblock_xp_6 - Kaeso (ptlthg)
	milestone := 0
	for _, objectiveId := range userProfile.Objectives.Tutorial {
		if strings.HasPrefix(objectiveId, "dna_analysis_rewardskyblock_xp_") {
			parts := strings.Split(objectiveId, "_")
			levelStr := parts[len(parts)-1]
			level, err := strconv.Atoi(levelStr)
			if err == nil && level > milestone {
				milestone = level
			}

			if milestone >= constants.MAX_DNA_ANALYSIS_MILESTONE {
				break
			}
		}
	}

	return models.DNAAnalysisMilestone{
		Level:    milestone,
		MaxLevel: constants.MAX_DNA_ANALYSIS_MILESTONE,
	}
}

func getMutations(userProfile *skycrypttypes.Member) []models.Mutation {
	output := []models.Mutation{}
	for _, mutationId := range constants.GREENHOUSE_MUTATIONS {
		output = append(output, models.Mutation{
			Name:     utility.TitleCase(mutationId),
			Texture:  fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), mutationId),
			Unlocked: slices.Contains(userProfile.Garden.DiscoveredGreenhouseCrops, mutationId),
			Max:      slices.Contains(userProfile.Garden.AnalyzedGreenhouseCrops, mutationId),
		})
	}

	return output
}

func GetGarden(userProfile *skycrypttypes.Member, gardenData *skycrypttypes.Garden) *models.Garden {
	return &models.Garden{
		Level:                stats.GetLevelByXp(int(gardenData.Experience), &stats.ExtraSkillData{Type: "garden"}),
		Visitors:             getVisitors(gardenData),
		CropMilestones:       getCropMilestones(gardenData),
		CropUpgrades:         getCropUpgrades(gardenData),
		Composter:            getComposter(gardenData),
		Plot:                 getPlotLayout(gardenData),
		GardenUpgrades:       getGardenUpgradeLevels(gardenData),
		GardenChips:          getGardenChips(userProfile),
		DNAAnalysisMilestone: getDNAAnalysisMilestone(userProfile),
		Mutations:            getMutations(userProfile),
	}
}
