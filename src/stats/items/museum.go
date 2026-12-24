package stats

import (
	"fmt"
	"maps"
	"runtime"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"skycrypt/src/utility"
	"slices"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	"golang.org/x/sync/errgroup"
)

// decodeMuseumEntries decodes the entries in parallel, in input order; nil marks an entry that failed to decode.
// Only decoding runs in parallel: the item batch processor that follows shares caches and stays on one goroutine.
func decodeMuseumEntries(entries []skycrypttypes.MuseumItem) []*models.DecodedInventory {
	decoded := make([]*models.DecodedInventory, len(entries))
	var group errgroup.Group
	// GOMAXPROCS, not NumCPU: prefork children run with GOMAXPROCS(1), where more goroutines add nothing.
	group.SetLimit(runtime.GOMAXPROCS(0))
	for i := range entries {
		group.Go(func() error {
			// errgroup does not recover: a panic here would kill the process, not just this request.
			defer func() { _ = recover() }()
			if inventory, err := utility.DecodeInventory(&entries[i].Items.Data); err == nil {
				decoded[i] = inventory
			}
			return nil
		})
	}
	_ = group.Wait()
	return decoded
}

func decodeMuseumItems(museumData *skycrypttypes.Museum, enabledPacks ...[]string) models.DecodedMuseumItems {
	output := models.DecodedMuseumItems{
		Items:   make(map[string]models.ProcessedMuseumItem),
		Special: []models.ProcessedMuseumItem{},
		Value:   0,
	}
	processItems := newItemBatchProcessor("museum", enabledPacks...)

	itemIds := make([]string, 0, len(*museumData.Items))
	itemEntries := make([]skycrypttypes.MuseumItem, 0, len(*museumData.Items))
	for itemId, itemData := range *museumData.Items {
		itemIds = append(itemIds, itemId)
		itemEntries = append(itemEntries, itemData)
	}

	for i, decodedItem := range decodeMuseumEntries(itemEntries) {
		if decodedItem == nil {
			continue
		}

		itemId := itemIds[i]
		processedItems := processItems(decodedItem.Items)
		if len(processedItems) == 0 {
			continue
		}
		data := models.ProcessedMuseumItem{
			Items:           processedItems,
			SkyblockID:      itemId,
			Missing:         false,
			DonatedAsAChild: false,
		}

		output.Items[itemId] = data
	}

	for _, decodedItem := range decodeMuseumEntries(*museumData.Special) {
		if decodedItem == nil {
			continue
		}

		processedItem := processItems(decodedItem.Items)
		if len(processedItem) == 0 {
			continue
		}
		data := models.ProcessedMuseumItem{
			Items:           processedItem,
			Missing:         false,
			DonatedAsAChild: false,
		}

		output.Special = append(output.Special, data)
	}

	return output
}

// GetOwnedMuseumSkillGear decodes the donated museum items GetSkillGear can use: the ones in a skill's museum
// category. Every museum entry is its own gzipped NBT blob, and most of a museum is combat and dungeon gear, so
// decoding all of it only to discard it was about a third of a combined build.
func GetOwnedMuseumSkillGear(museumData *skycrypttypes.Museum, enabledPacks ...[]string) []models.ProcessedItem {
	if museumData == nil {
		return []models.ProcessedItem{}
	}

	var entries []skycrypttypes.MuseumItem
	if museumData.Items != nil {
		// In a fixed order: which of two equal items the gear sections pick depends on it.
		for _, itemId := range slices.Sorted(maps.Keys(*museumData.Items)) {
			itemData := (*museumData.Items)[itemId]
			if !itemData.Borrowing && museumEntryMayHoldSkillGear(itemId) {
				entries = append(entries, itemData)
			}
		}
	}

	// Special items have no ID to judge them by, and there are few of them.
	if museumData.Special != nil {
		for _, itemData := range *museumData.Special {
			if !itemData.Borrowing {
				entries = append(entries, itemData)
			}
		}
	}

	output := []models.ProcessedItem{}
	processItems := newItemBatchProcessor("museum", enabledPacks...)
	for _, decodedItem := range decodeMuseumEntries(entries) {
		if decodedItem != nil {
			output = append(output, processItems(decodedItem.Items)...)
		}
	}

	return output
}

// museumEntryMayHoldSkillGear reports whether the museum entry stored under id can hold an item GetSkillGear
// picks, judging by the museum category of the item, or of the pieces when id is an armor set. An ID the item
// list doesn't know is kept, so a new item is never dropped by mistake.
func museumEntryMayHoldSkillGear(id string) bool {
	if item, ok := constants.GetItem(id); ok {
		return item.MuseumData == nil || isSkillGearCategory(item.MuseumData.Category)
	}

	pieces := constants.Museum().ArmorSets[id]
	if len(pieces) == 0 {
		return true
	}
	for _, piece := range pieces {
		item, ok := constants.GetItem(piece)
		if !ok || item.MuseumData == nil || isSkillGearCategory(item.MuseumData.Category) {
			return true
		}
	}
	return false
}

func markChildrenAsDonated(children string, output *map[string]models.ProcessedMuseumItem, decodedMuseum models.DecodedMuseumItems) {
	if _, exists := decodedMuseum.Items[children]; exists {
		(*output)[children] = decodedMuseum.Items[children]
	} else {
		(*output)[children] = models.ProcessedMuseumItem{
			SkyblockID:      children,
			DonatedAsAChild: true,
		}
	}

	if childOfChild, exists := constants.Museum().Children[children]; exists && childOfChild != "" {
		markChildrenAsDonated(childOfChild, output, decodedMuseum)
	}
}

func getCategoryItems(category string, output map[string]models.ProcessedMuseumItem) []string {
	categoryList := constants.Museum().Categories[category]
	if categoryList == nil {
		return []string{}
	}

	var result []string
	for _, item := range categoryList {
		if _, exists := output[item]; exists {
			result = append(result, item)
		}
	}
	return result
}

func ProcessMuseumItems(sharedMuseum *skycrypttypes.Museum, enabledPacks ...[]string) models.MuseumResult {
	// The museum can be shared between concurrent requests, so defaults go on a copy.
	museumCopy := *sharedMuseum
	museumData := &museumCopy
	if museumData.Items == nil {
		museumData.Items = &map[string]skycrypttypes.MuseumItem{}
	}

	if museumData.Special == nil {
		museumData.Special = &[]skycrypttypes.MuseumItem{}
	}

	decodedMuseum := decodeMuseumItems(museumData, enabledPacks...)

	output := make(map[string]models.ProcessedMuseumItem)
	for _, itemId := range constants.Museum().GetAllItems() {
		_, exists := (*museumData.Items)[itemId]
		_, alreadySet := output[itemId]
		if !exists && !alreadySet {
			output[itemId] = models.ProcessedMuseumItem{
				SkyblockID: itemId,
				Missing:    true,
			}
			continue
		}

		if _, hasChildren := constants.Museum().Children[itemId]; hasChildren {
			markChildrenAsDonated(itemId, &output, decodedMuseum)
		}

		if itemData, exists := decodedMuseum.Items[itemId]; exists {
			output[itemId] = itemData
		}
	}

	categories := make(map[string]models.MuseumStats)
	for _, cat := range constants.MUSEUM_CATEGORIES {
		items := getCategoryItems(cat, output)
		nonMissing := 0
		for _, item := range items {
			if !output[item].Missing {
				nonMissing++
			}
		}
		categories[cat] = models.MuseumStats{
			Amount: nonMissing,
			Total:  len(items),
		}
	}

	totalNonMissing := 0
	for _, item := range output {
		if !item.Missing {
			totalNonMissing++
		}
	}

	return models.MuseumResult{
		Value:     museumData.Value,
		Appraisal: museumData.Appraisal,
		Total: models.MuseumStats{
			Amount: totalNonMissing,
			Total:  len(output),
		},
		Categories: categories,
		Special: models.MuseumSpecialStats{
			Amount: len(decodedMuseum.Special),
		},
		Items:        output,
		SpecialItems: decodedMuseum.Special,
	}
}

func formatProgressBar(amount, total int, completedColor, missingColor string) string {
	barLength := 25
	progress := float64(amount) / float64(total)
	if progress > 1 {
		progress = 1
	}

	progressBars := int(progress * float64(barLength))
	emptyBars := barLength - progressBars

	var output string
	for range progressBars {
		output += fmt.Sprintf("§%s§l§m-", completedColor)
	}
	for range emptyBars {
		output += fmt.Sprintf("§%s§l§m-", missingColor)
	}
	output += "§r"

	return output

}

func formatMuseumItemProgress(item *models.MuseumInventoryItem, museumData models.MuseumResult) *models.MuseumInventoryItem {
	switch item.ProgressType {
	case "appraisal":
		appraisalMsg := "§cNo"
		if museumData.Appraisal {
			appraisalMsg = "§aYes"
		}

		item.Lore = append(item.Lore,
			fmt.Sprintf("§7Museum Appraisal Unlocked: %s", appraisalMsg),
			"",
			fmt.Sprintf("§7Museum Value: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(museumData.Value)), utility.FormatNumber(museumData.Value)),
		)
	case "special":
		item.Lore = append(item.Lore, fmt.Sprintf(`§7Items Donated: §b%d`, museumData.Special.Amount), "", "§eClick to view!")
	case "total":
		item.Lore = append(item.Lore,
			fmt.Sprintf("§7Items Donated: §e%d§6%%", (museumData.Total.Amount*100)/max(museumData.Total.Total, 1)),
			fmt.Sprintf("%s §b%d §9/ §b%d", formatProgressBar(museumData.Total.Amount, museumData.Total.Total, "9", "f"), museumData.Total.Amount, museumData.Total.Total),
			"",
			"§eClick to view!",
		)
	default:
		if stats, exists := museumData.Categories[item.ProgressType]; exists {
			item.Lore = append(item.Lore,
				fmt.Sprintf("§7Items Donated: §e%d§6%%", (stats.Amount*100)/max(stats.Total, 1)),
				fmt.Sprintf("%s §b%d §9/ §b%d", formatProgressBar(stats.Amount, stats.Total, "9", "f"), stats.Amount, stats.Total),
				"",
				"§eClick to view!",
			)
		}
	}

	return item
}

func getMuseumSectionAmount(museumData models.MuseumResult, section string) int {
	if section == "special" {
		return museumData.Special.Amount
	}

	if stats, exists := museumData.Categories[section]; exists {
		return stats.Total
	}

	return 0
}

func getMuseumCategoryItems(section string) []string {
	return constants.Museum().Categories[section]
}

func GetMuseum(museum *skycrypttypes.Museum, enabledPacks ...[]string) []models.ProcessedItem {
	if museum == nil {
		return make([]models.ProcessedItem, 6*9)
	}

	museumItems := ProcessMuseumItems(museum, enabledPacks...)

	output := make([]models.ProcessedItem, 6*9)
	for _, item := range constants.MUSEUM_INVENTORY {
		// Setup the frame for the museum
		itemSlot := formatMuseumItemProgress(&item, museumItems)
		itemSlot.Texture = fmt.Sprintf("%s%s", utility.GetDomain(), itemSlot.Texture)

		if itemSlot.InventoryType == "" {
			output[itemSlot.Position] = itemSlot.ProcessedItem
			continue
		}

		museumItemsSection := getMuseumSectionAmount(museumItems, itemSlot.InventoryType)
		pages := museumItemsSection / len(constants.MUSEUM_INVENTORY_ITEM_SLOTS)
		if museumItemsSection%len(constants.MUSEUM_INVENTORY_ITEM_SLOTS) != 0 {
			pages++
		}

		// Reserve space for items in the slot
		itemSlot.ProcessedItem.ContainsItems = make([]models.ProcessedItem, pages*54)

		for page := range pages {
			// CATEGORIES
			for index, slot := range constants.MUSEUM_INVENTORY_ITEM_SLOTS {
				slotIndex := index + page*len(constants.MUSEUM_INVENTORY_ITEM_SLOTS)
				// SPECIAL ITEMS CATEGORY
				if itemSlot.InventoryType == "special" {
					if slotIndex >= len(museumItems.SpecialItems) {
						continue
					}

					itemSlot.ProcessedItem.ContainsItems[slot+page*54] = museumItems.SpecialItems[slotIndex].Items[0]
					continue
				}

				// OTHER CATEGORIES
				categoryItemsAmount := getMuseumSectionAmount(museumItems, itemSlot.InventoryType)
				if slotIndex >= categoryItemsAmount {
					continue
				}

				categoryItems := getMuseumCategoryItems(itemSlot.InventoryType)
				if categoryItems == nil || slotIndex >= len(categoryItems) {
					continue
				}

				itemId := categoryItems[slotIndex]
				if itemId == "" {
					continue
				}

				museumItem := museumItems.Items[itemId]

				// MISSING ITEM
				if museumItem.SkyblockID == "" || museumItem.Missing {
					var itemData models.ProcessedItem
					if _, isArmorSet := constants.Museum().ArmorSets[itemId]; isArmorSet {
						itemData = constants.MUSEUM_INVENTORY_MISSING_ARMOR_SET_TEMPLATE
					} else {
						itemData = constants.MUSEUM_INVENTORY_MISSING_ITEM_TEMPLATE
					}
					itemData.Texture = fmt.Sprintf("%s%s", utility.GetDomain(), itemData.Texture)

					itemName := constants.Museum().ArmorSetToId[itemId]
					if itemName == "" {
						itemName = itemId
					}

					itemData.DisplayName = utility.TitleCase(itemName)
					itemSlot.ProcessedItem.ContainsItems[slot+page*54] = itemData
					continue
				}

				// DONATED HIGHER TIER
				if museumItem.DonatedAsAChild {
					itemData := constants.MUSEUM_INVENTORY_HIGHER_TIER_DONATED_TEMPLATE
					itemData.Texture = fmt.Sprintf("%s%s", utility.GetDomain(), itemData.Texture)

					itemName := constants.Museum().ArmorSetToId[itemId]
					if itemName == "" {
						itemName = itemId
					}

					itemData.DisplayName = utility.TitleCase(itemName)
					itemSlot.ProcessedItem.ContainsItems[slot+page*54] = itemData
					continue
				}

				// NORMAL ITEM
				itemData := museumItem.Items[0]
				if len(museumItem.Items) > 1 {
					itemData.ContainsItems = museumItem.Items
				}

				itemSlot.ProcessedItem.ContainsItems[slot+page*54] = itemData

			}
		}

		output[itemSlot.Position] = itemSlot.ProcessedItem
	}

	return output
}
