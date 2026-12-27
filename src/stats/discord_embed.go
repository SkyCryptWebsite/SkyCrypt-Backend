package stats

import (
	"math"
	"skycrypt/src/models"
	"skycrypt/src/utility"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func getSkillsForEmbed(skills *models.Skills) models.EmbedDataSkills {
	output := models.EmbedDataSkills{
		SkillAverage: math.Floor(skills.AverageSkillLevelWithProgress),
		Skills:       make(map[string]int, len(skills.Skills)),
	}

	for skill, level := range skills.Skills {
		output.Skills[skill] = int(level.Level)
	}

	return output
}

func getDungeonsForEmbed(dungeons *models.DungeonsOutput) models.EmbedDataDungeons {
	output := models.EmbedDataDungeons{
		Dungeoneering: math.Floor(dungeons.Level.LevelWithProgress),
		ClassAverage:  math.Floor(dungeons.Classes.ClassAverageWithProgress),
		Classes:       make(map[string]int, len(dungeons.Classes.Classes)),
	}

	for class, level := range dungeons.Classes.Classes {
		output.Classes[class] = level.Level
	}

	return output
}

func getSlayersForEmbed(slayers *models.SlayersOutput) models.EmbedDataSlayers {
	output := models.EmbedDataSlayers{
		Experience: slayers.TotalSlayerExperience,
		Slayers:    make(map[string]int, len(slayers.Data)),
	}

	for slayer, level := range slayers.Data {
		output.Slayers[slayer] = level.Level.Level
	}

	return output
}

func GetEmbedData(mowojang *models.MowojangResponse, player *skycrypttypes.Player, userProfile *skycrypttypes.Member, profile *skycrypttypes.Profile, networth *models.EmbedNetworth) *models.EmbedData {
	skills := GetSkills(userProfile, profile, player)
	dungeons := GetDungeons(userProfile)
	slayers := GetSlayers(userProfile)

	bank := 0.0
	if profile.Banking != nil && profile.Banking.Balance != nil {
		bank = *profile.Banking.Balance
	}

	bank += userProfile.Profile.BankAccount

	if networth != nil {
		networth = &models.EmbedNetworth{
			Normal:      utility.RoundFloat(networth.Normal, 1),
			NonCosmetic: utility.RoundFloat(networth.NonCosmetic, 1),
		}
	}

	return &models.EmbedData{
		Username:        mowojang.Name,
		Rank:            *GetRank(player),
		Uuid:            mowojang.UUID,
		ProfileId:       profile.ProfileID,
		ProfileCuteName: profile.CuteName,
		Joined:          userProfile.Profile.FirstJoin,
		GameMode:        profile.GameMode,
		SkyBlockLevel:   GetSkyBlockLevel(userProfile).LevelWithProgress,
		Skills:          getSkillsForEmbed(skills),
		Networth:        networth,
		Purse:           utility.RoundFloat(userProfile.Currencies.CoinPurse, 1),
		Bank:            utility.RoundFloat(bank, 1),
		Dungeons:        getDungeonsForEmbed(dungeons),
		Slayers:         getSlayersForEmbed(slayers),
	}
}
