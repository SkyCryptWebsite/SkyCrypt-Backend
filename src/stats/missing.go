package stats

import (
	"cmp"
	"fmt"
	"math"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	stats "skycrypt/src/stats/items"
	"skycrypt/src/utility"
	"slices"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
)

func hasAccessory(accessories *[]models.InsertAccessory, id string, rarity string, ignoreRarity bool) bool {
	for _, accessory := range *accessories {
		if accessory.Id == id {
			if ignoreRarity {
				return true
			}

			itemRarity := slices.Index(constants.RARITIES, accessory.Rarity)
			if accessory.Recombobulated {
				itemRarity--
			}

			if itemRarity >= slices.Index(constants.RARITIES, rarity) {
				return true
			}
		}
	}

	return false
}

// accessoryOwnership answers hasAccessory from a map. It holds the highest effective rarity owned per ID, which
// is all hasAccessory compares against.
type accessoryOwnership map[string]int

func ownedAccessories(accessories []models.InsertAccessory) accessoryOwnership {
	owned := make(accessoryOwnership, len(accessories))
	for _, accessory := range accessories {
		itemRarity := slices.Index(constants.RARITIES, accessory.Rarity)
		if accessory.Recombobulated {
			itemRarity--
		}
		if current, exists := owned[accessory.Id]; !exists || itemRarity > current {
			owned[accessory.Id] = itemRarity
		}
	}
	return owned
}

func (owned accessoryOwnership) has(id string, rarity string, ignoreRarity bool) bool {
	best, exists := owned[id]
	if !exists {
		return false
	}
	return ignoreRarity || best >= slices.Index(constants.RARITIES, rarity)
}

func getAccessory(accessories *[]models.InsertAccessory, id string) (*models.InsertAccessory, bool) {
	for i := range *accessories {
		if (*accessories)[i].Id == id {
			return &(*accessories)[i], true
		}
	}
	return &models.InsertAccessory{}, false
}

// getEnrichments counts enrichable accessories with and without an enrichment. Since 0.27.3 every enrichment
// grants +1 Tuning Point whatever its type, so only the counts matter.
func getEnrichments(accessories []models.InsertAccessory) models.EnrichmentsOutput {
	output := models.EnrichmentsOutput{}
	for _, item := range accessories {
		specialAccessory, exists := constants.SPECIAL_ACCESSORIES[item.Id]
		if slices.Index(constants.RARITIES, item.Rarity) < slices.Index(constants.RARITIES, "legendary") || (exists && !specialAccessory.AllowsEnrichment) || item.IsInactive {
			continue
		}

		if item.Tag.ExtraAttributes.TalismanEnrichment == "" {
			output.Missing++
		} else {
			output.Applied++
		}
	}

	return output
}

func GetRecombobulatedCount(accessories []models.InsertAccessory) int {
	count := 0
	for _, accessory := range accessories {
		specialAccessory, exists := constants.SPECIAL_ACCESSORIES[accessory.Id]
		if exists && !specialAccessory.AllowsRecomb {
			continue
		}

		if accessory.Tag.ExtraAttributes.Recombobulated > 0 {
			count++
		}
	}

	return count
}

func GetMagicalPower(rarity string, id string) int {
	if id == "HEGEMONY_ARTIFACT" {
		return (2 * constants.MAGICAL_POWER[rarity])
	}

	return constants.MAGICAL_POWER[rarity]
}

func getMagicalPowerData(accessories *[]models.InsertAccessory, userProfile *skycrypttypes.Member) models.GetMagicalPowerOutput {
	output := models.GetMagicalPowerOutput{
		Rarities: models.GetMagicalPowerRarities{},
	}

	for _, rarity := range constants.RARITIES {
		output.Rarities[rarity] = struct {
			Amount       int `json:"amount"`
			MagicalPower int `json:"magicalPower"`
		}{
			Amount:       0,
			MagicalPower: 0,
		}
	}

	for _, accessory := range *accessories {
		if accessory.IsInactive {
			continue
		}

		magicalPower := GetMagicalPower(accessory.Rarity, accessory.Id)

		rarity := output.Rarities[accessory.Rarity]
		rarity.MagicalPower += magicalPower
		rarity.Amount++
		output.Rarities[accessory.Rarity] = rarity

		output.Accessories += magicalPower
		output.Total += magicalPower

		switch accessory.Id {
		case "ABICASE":
			abiphoneContacts := len(userProfile.CrimsonIsle.Abiphone.ActiveContacts)
			output.Abiphone += int(abiphoneContacts / 2)
			output.Total += int(abiphoneContacts / 2)

		case "HEGEMONY_ARTIFACT":
			output.Hegemony.Rarity = accessory.Rarity
			output.Hegemony.Amount += magicalPower
		}
	}

	return output
}

// accessoryRef is the part of a known accessory getMissing compares. The catalog's ~700 entries used to be copied
// into full InsertAccessory values (each carrying an empty ProcessedItem) three times per build: about 2% of all
// allocation in production.
type accessoryRef struct {
	id     string
	rarity string
}

func getMissing(accessories *[]models.InsertAccessory, accessoryIds []models.AccessoryIds) models.MissingOutput {
	ACCESSORIES := constants.GetAllAccessories()
	unique := make([]accessoryRef, len(ACCESSORIES))
	for i, acc := range ACCESSORIES {
		unique[i] = accessoryRef{id: acc.SkyBlockID, rarity: acc.Rarity}
	}

	for _, item := range unique {
		var aliases, exists = constants.ACCESSORY_ALIASES[item.id]
		if !exists {
			continue
		}

		for _, duplicate := range aliases {
			if hasAccessory(accessories, duplicate, "", true) {
				accessory, found := getAccessory(accessories, duplicate)
				if found {
					accessory.Id = item.id
				}
			}
		}
	}

	// The alias pass above is done renaming, so index what the player owns once instead of scanning the list
	// for each of the ~700 known accessories.
	owned := ownedAccessories(*accessories)

	filteredMissing := make([]accessoryRef, 0, len(unique))
	for _, missingAccessory := range unique {
		if owned.has(missingAccessory.id, missingAccessory.rarity, true) {
			continue
		}

		shouldKeep := true
		for _, upgrade := range constants.GetUpgradeList(missingAccessory.id) {
			if owned.has(upgrade, missingAccessory.rarity, false) {
				shouldKeep = false
				break
			}
		}

		if shouldKeep {
			filteredMissing = append(filteredMissing, missingAccessory)
		}
	}

	upgrades := make([]models.ProcessedItem, 0)
	other := make([]models.ProcessedItem, 0)
	for _, missingAccessory := range filteredMissing {
		accessory, _ := constants.GetItem(missingAccessory.id)
		object := models.ProcessedItem{
			Texture:     accessory.Texture,
			DisplayName: accessory.Name,
			Rarity:      missingAccessory.rarity,
			Id:          missingAccessory.id,
		}

		// Wiki links
		NEUItem, err := notenoughupdates.GetItem(missingAccessory.id)
		if err == nil && len(NEUItem.Wiki) > 0 {
			if len(NEUItem.Wiki) == 1 {
				if !strings.HasPrefix(NEUItem.Wiki[0], "https://wiki.hypixel.net/") {
					object.Wiki = &NEUItem.Wiki[0]
				}
			} else {
				if strings.HasPrefix(NEUItem.Wiki[0], "https://wiki.hypixel.net/") {
					object.Wiki = &NEUItem.Wiki[1]
				} else {
					object.Wiki = &NEUItem.Wiki[0]
				}
			}
		}

		upgradeList := constants.GetUpgradeList(missingAccessory.id)
		specialAccessory, isSpecial := constants.SPECIAL_ACCESSORIES[missingAccessory.id]

		if (len(upgradeList) > 0 && upgradeList[0] != missingAccessory.id) || (isSpecial && len(specialAccessory.Rarities) > 0) {
			upgrades = append(upgrades, object)
		} else {
			other = append(other, object)
		}
	}

	return models.MissingOutput{
		Upgrades:     upgrades,
		Other:        other,
		AccessoryIds: accessoryIds,
	}
}

// priceLore formats a missing accessory's price, with the price per magical power when it has any.
func priceLore(price float64, magicalPower int) string {
	if magicalPower <= 0 {
		return fmt.Sprintf("§7Price: §6%s Coins", utility.AddCommas(int(price)))
	}
	return fmt.Sprintf("§7Price: §6%s Coins §7(§6%s§7 per MP)", utility.AddCommas(int(price)), utility.FormatNumber(price/float64(magicalPower)))
}

func coinsPerMagicalPower(item models.ProcessedItem) float64 {
	magicalPower := GetMagicalPower(item.Rarity, item.Id)
	if magicalPower <= 0 {
		return math.Inf(1)
	}
	return item.Price / float64(magicalPower)
}

func addMissingDataToTheAccessory(accessories *[]models.ProcessedItem, prices map[string]float64) {
	for i := range *accessories {
		specialAccessory := constants.SPECIAL_ACCESSORIES[(*accessories)[i].Id]
		if specialAccessory.CustomPrice {
			// Custom Price (POWER_RELIC for example)
			if (*accessories)[i].Id == "POWER_RELIC" && (*accessories)[i].Rarity == "legendary" {
				price := 0.0
				if powerRelic, ok := constants.GetItem("POWER_RELIC"); ok {
					for _, slot := range powerRelic.GemstoneSlots {
						price += prices[fmt.Sprintf("PERFECT_%s_GEM", slot.SlotType)]
					}
				}

				(*accessories)[i].Lore = append((*accessories)[i].Lore, "", priceLore(price, GetMagicalPower((*accessories)[i].Rarity, (*accessories)[i].Id)))
				(*accessories)[i].Price = price
				continue
			}

			// Item Upgrade (POWER_RELIC with all perfect gemstones for example)
			if specialAccessory.Upgrade != nil {
				upgradeItem := specialAccessory.Upgrade.Item
				upgradeCost := specialAccessory.Upgrade.Cost
				if upgradeItem != "" && upgradeCost != nil {
					amount := upgradeCost[(*accessories)[i].Rarity]
					if amount > 0 {
						price := prices[upgradeItem] * float64(amount)
						(*accessories)[i].Lore = append((*accessories)[i].Lore, "", priceLore(price, GetMagicalPower((*accessories)[i].Rarity, (*accessories)[i].Id)))
						(*accessories)[i].Price = price
						continue
					}
				}
			}

		}

		price := prices[(*accessories)[i].Id]
		if price > 0 {
			(*accessories)[i].Lore = append((*accessories)[i].Lore, "", priceLore(price, GetMagicalPower((*accessories)[i].Rarity, (*accessories)[i].Id)))
			(*accessories)[i].Price = price
		}
	}

	slices.SortStableFunc(*accessories, func(a, b models.ProcessedItem) int {
		if (a.Price == 0) != (b.Price == 0) {
			if a.Price == 0 {
				return 1
			}
			return -1
		}
		return cmp.Compare(coinsPerMagicalPower(a), coinsPerMagicalPower(b))
	})

}

func GetMissingAccessories(accessories models.AccessoriesOutput, userProfile *skycrypttypes.Member) *models.GetMissingAccessoresOutput {
	if len(accessories.AccessoryIds) == 0 && accessories.Accessories == nil {
		return &models.GetMissingAccessoresOutput{}
	}

	missingAccessories := getMissing(&accessories.Accessories, accessories.AccessoryIds)

	prices, err := skyhelpernetworthgo.GetPrices(true, 0, 0)
	if err == nil {
		addMissingDataToTheAccessory(&missingAccessories.Other, prices)
		addMissingDataToTheAccessory(&missingAccessories.Upgrades, prices)
	}

	var activeAccessories []models.InsertAccessory
	for _, accessory := range accessories.Accessories {
		if !accessory.IsInactive {
			activeAccessories = append(activeAccessories, accessory)
		}
	}

	processedItems := make([]models.ProcessedItem, len(accessories.Accessories))
	for i, accessory := range accessories.Accessories {
		processedItems[i] = accessory.ProcessedItem
		processedItems[i].IsInactive = &accessory.IsInactive
	}

	output := &models.GetMissingAccessoresOutput{
		Stats:               stats.GetStatsFromItems(processedItems),
		Enrichments:         getEnrichments(accessories.Accessories),
		Unique:              len(activeAccessories),
		Total:               constants.GetUniqueAccessoriesCount(),
		Recombobulated:      GetRecombobulatedCount(activeAccessories),
		TotalRecombobulated: constants.GetRecombableAccessoriesCount(),
		SelectedPower:       userProfile.AccessoryBagStorage.SelectedPower,
		MagicalPower:        getMagicalPowerData(&activeAccessories, userProfile),
		Accessories:         stats.StripItems(&processedItems),
		Upgrades:            stats.StripItems(&missingAccessories.Upgrades),
		Missing:             stats.StripItems(&missingAccessories.Other),
	}

	return output
}
