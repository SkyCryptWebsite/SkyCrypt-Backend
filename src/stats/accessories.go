package stats

import (
	"fmt"
	"maps"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	stats "skycrypt/src/stats/items"
	"skycrypt/src/utility"
	"slices"
	"sort"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

func loreContains(lore []string, text string) bool {
	for _, line := range lore {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func appendInactiveLore(accessory *models.InsertAccessory, text string) {
	if loreContains(accessory.Lore, "§7Inactive:") {
		return
	}
	accessory.Lore = append(accessory.Lore, "", text)
}

func GetAccessories(useProfile *skycrypttypes.Member, processedItems map[string][]models.ProcessedItem) *models.GetMissingAccessoresOutput {
	talismanBag := processedItems["talisman_bag"]
	accessories := make([]models.InsertAccessory, 0)
	for _, item := range talismanBag {
		id := stats.GetId(item)
		if len(id) == 0 {
			continue
		}

		newAccessory := models.InsertAccessory{
			ProcessedItem: item,
			Id:            id,
			Rarity:        item.Rarity,
		}

		accessories = append(accessories, newAccessory)
	}

	// Each backpack is its own "backpack_<n>" inventory. Sorted, so the output doesn't follow map order.
	inventoryKeys := []string{"inventory", "enderchest"}
	for _, inventoryId := range slices.Sorted(maps.Keys(processedItems)) {
		if strings.HasPrefix(inventoryId, "backpack_") {
			inventoryKeys = append(inventoryKeys, inventoryId)
		}
	}
	for _, inventoryId := range inventoryKeys {
		location, _, _ := strings.Cut(inventoryId, "_")
		for _, item := range processedItems[inventoryId] {
			if slices.Contains(item.Categories, "accessory") {
				id := stats.GetId(item)
				if len(id) == 0 {
					continue
				}

				item.Lore = append(item.Lore, "", fmt.Sprintf("§7Inactive: §cFound in %s", utility.TitleCase(location)))
				newAccessory := models.InsertAccessory{
					ProcessedItem: item,
					Id:            id,
					Rarity:        item.Rarity,
					IsInactive:    true,
				}

				accessories = append(accessories, newAccessory)
			}
		}
	}

	markInactiveAccessories(accessories)

	sort.Sort(itemSorter(accessories))

	return GetMissingAccessories(accessories, useProfile)
}

// markInactiveAccessories marks the accessories of the bag that don't count: duplicates, and those with an upgrade in
// the bag. What lies outside the bag is inactive already, and changes nothing for the bag.
func markInactiveAccessories(accessories []models.InsertAccessory) {
	// Of each accessory the first one with the highest rarity counts.
	counted := map[string]int{}
	byId := map[string][]int{}
	for i, accessory := range accessories {
		if accessory.IsInactive {
			continue
		}
		byId[accessory.Id] = append(byId[accessory.Id], i)
		baseId := constants.GetBaseIdFromAlias(accessory.Id)
		best, ok := counted[baseId]
		if !ok || utility.RarityNameToInt(accessory.Rarity) > utility.RarityNameToInt(accessories[best].Rarity) {
			counted[baseId] = i
		}
	}

	for i := range accessories {
		best := counted[constants.GetBaseIdFromAlias(accessories[i].Id)]
		if accessories[i].IsInactive || i == best {
			continue
		}
		reason := "Duplicate"
		if accessories[i].Rarity != accessories[best].Rarity {
			reason = "Lower rarity duplicate"
		}
		accessories[i].IsInactive = true
		appendInactiveLore(&accessories[i], fmt.Sprintf("§7Inactive: §c%s of %s", reason, accessories[best].DisplayName))
	}

	for _, accessory := range accessories {
		if accessory.IsInactive {
			continue
		}
		upgradeList := constants.GetUpgradeList(accessory.Id)
		for _, lower := range upgradeList[:max(slices.Index(upgradeList, accessory.Id), 0)] {
			for _, j := range byId[lower] {
				accessories[j].IsInactive = true
				appendInactiveLore(&accessories[j], fmt.Sprintf("§7Inactive: §cUpgraded to %s", accessory.DisplayName))
			}
		}
	}
}

type itemSorter []models.InsertAccessory

func (s itemSorter) Len() int {
	return len(s)
}

func (s itemSorter) Swap(i, j int) {
	s[i], s[j] = s[j], s[i]
}

func (s itemSorter) Less(i, j int) bool {
	a, b := s[i], s[j]

	if a.Rarity != b.Rarity {
		aIndex := utility.IndexOf(constants.RARITIES, a.Rarity)
		bIndex := utility.IndexOf(constants.RARITIES, b.Rarity)
		return bIndex < aIndex
	}

	if a.Source == "inventory" && b.Source != "inventory" {
		return true
	}

	if a.Source != "inventory" && b.Source == "inventory" {
		return false
	}

	return strings.Compare(a.DisplayName, b.DisplayName) < 0
}
