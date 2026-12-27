package stats

import (
	"fmt"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"slices"

	"skycrypt/src/constants"
	"skycrypt/src/lib"
	"skycrypt/src/models"
	"skycrypt/src/utility"
	"strings"

	mbr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer/src/MinecraftBlockRenderer"
	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
)

func ProcessItems(items []*skycrypttypes.Item, source string, enabledPacks ...[]string) []models.ProcessedItem {
	return ProcessItemsWithNEUCache(items, source, map[string]models.NEUItem{}, enabledPacks...)
}

// newItemBatchProcessor processes several item lists, such as one per museum entry, with one NEU cache and texture
// context that ProcessItems would otherwise build again for every list. Use the result from one goroutine.
func newItemBatchProcessor(source string, enabledPacks ...[]string) func([]*skycrypttypes.Item) []models.ProcessedItem {
	neuItemCache := map[string]models.NEUItem{}
	textureCtx := lib.NewTextureApplyContext(enabledPacks...)
	textureCtx.DisableRuntimeRender = true
	return func(items []*skycrypttypes.Item) []models.ProcessedItem {
		return processItems(items, source, neuItemCache, textureCtx)
	}
}

func ProcessItemsWithNEUCache(items []*skycrypttypes.Item, source string, neuItemCache map[string]models.NEUItem, enabledPacks ...[]string) []models.ProcessedItem {
	if neuItemCache == nil {
		neuItemCache = map[string]models.NEUItem{}
	}
	textureCtx := lib.NewTextureApplyContext(enabledPacks...)
	textureCtx.DisableRuntimeRender = true
	return processItems(items, source, neuItemCache, textureCtx)
}

func processItems(items []*skycrypttypes.Item, source string, neuItemCache map[string]models.NEUItem, textureCtx lib.TextureApplyContext) []models.ProcessedItem {
	processedItems := make([]models.ProcessedItem, 0, len(items))
	for _, item := range items {
		processedItem := processItem(item, source, neuItemCache, textureCtx)
		processedItem.ItemIndex = len(processedItems)

		processedItems = append(processedItems, processedItem)
	}

	return processedItems
}

func processItem(item *skycrypttypes.Item, source string, neuItemCache map[string]models.NEUItem, textureCtx lib.TextureApplyContext) models.ProcessedItem {
	if item == nil || item.Tag == nil {
		return models.ProcessedItem{}
	}

	processedItem := models.ProcessedItem{
		Item:        *item,
		DisplayName: item.Tag.Display.Name,
		Lore:        item.Tag.Display.Lore,
		Source:      source,
	}

	itemType := ParseItemTypeFromLore(processedItem.Lore, *item)
	processedItem.Rarity = itemType.Rarity
	processedItem.Categories = itemType.Categories

	if item.Tag.ExtraAttributes != nil {
		processedItem.Recombobulated = item.Tag.ExtraAttributes.Recombobulated == 1
		if processedItem.Recombobulated {
			processedItem.Lore = append(slices.Clip(processedItem.Lore), "§8(Recombobulated)")
		}
		if item.Tag.SkullOwner == nil {
			// Do not apply shiny effecet to skulls
			processedItem.Shiny = len(item.Tag.ExtraAttributes.Enchantments) > 0
		}

		leather := item.ID != nil && *item.ID >= 298 && *item.ID <= 301
		color := armorColor(item.Tag.Display.Color, leather, item.Tag.ExtraAttributes.DyeItem, item.Tag.ExtraAttributes.Id, utility.IsArmorHexColorsEnabled())
		if color != "" && !slices.Contains(constants.BLACKLISTED_HEX_ARMOR_PIECES, item.Tag.ExtraAttributes.Id) {
			processedItem.Lore = append(processedItem.Lore, "", "§7Color: "+color)
		}

		if item.Tag.ExtraAttributes.Timestamp != nil {
			var timestampStr string
			switch timestamp := item.Tag.ExtraAttributes.Timestamp.(type) {
			case float64:
				timestampStr = fmt.Sprintf("%.0f", timestamp)
			case string:
				parsedTimestamp := utility.ParseTimestamp(timestamp)
				timestampStr = fmt.Sprintf("%d", parsedTimestamp)
			case int64:
				timestampStr = fmt.Sprintf("%d", timestamp)
			default:
				fmt.Printf("Unexpected type for timestamp: %T, %s\n", item.Tag.ExtraAttributes.Timestamp, item.Tag.ExtraAttributes.Timestamp)
			}

			if timestampStr != "" {
				if len(timestampStr) == 10 {
					timestampStr += "000"
				}

				processedItem.Lore = append(processedItem.Lore, "", fmt.Sprintf("§7Obtained: §c{TIMESTAMP:%s}", timestampStr))
			}
		}

		if item.Tag.ExtraAttributes.Gems != nil {
			gems := ParseItemGems(item.Tag.ExtraAttributes.Gems, itemType.Rarity)
			if len(gems) > 0 {
				processedItem.Lore = append(processedItem.Lore, "", "§7Applied Gemstones:")
				for _, gem := range gems {
					processedItem.Lore = append(processedItem.Lore, fmt.Sprintf("§7 - %s", gem.Lore))
				}
			}
		}

		if item.Tag.ExtraAttributes.HecatombSRuns != 0 {
			AddLevelableEnchantmentsToLore(item.Tag.ExtraAttributes.HecatombSRuns, constants.ENCHANTMENT_LADDERS["hecatomb_s_runs"], &processedItem.Lore)
		}

		if item.Tag.ExtraAttributes.ChampionCombatXP != 0 {
			AddLevelableEnchantmentsToLore(int(item.Tag.ExtraAttributes.ChampionCombatXP), constants.ENCHANTMENT_LADDERS["champion_combat_xp"], &processedItem.Lore)
		}

		if item.Tag.ExtraAttributes.FarmedCultivating != 0 {
			AddLevelableEnchantmentsToLore(item.Tag.ExtraAttributes.FarmedCultivating, constants.ENCHANTMENT_LADDERS["farmed_cultivating"], &processedItem.Lore)
		}

		if item.Tag.ExtraAttributes.ExpertiseKills != 0 {
			AddLevelableEnchantmentsToLore(item.Tag.ExtraAttributes.ExpertiseKills, constants.ENCHANTMENT_LADDERS["expertise_kills"], &processedItem.Lore)
		}

		if item.Tag.ExtraAttributes.CompactBlocks != 0 {
			AddLevelableEnchantmentsToLore(item.Tag.ExtraAttributes.CompactBlocks, constants.ENCHANTMENT_LADDERS["compact_blocks"], &processedItem.Lore)
		}

		if wiki, ok := getNEUItemWiki(item.Tag.ExtraAttributes.Id, neuItemCache); ok {
			processedItem.Wiki = selectWikiLink(wiki)
		}
	}

	// POTIONS
	if item.ID != nil && *item.ID == 373 {
		damage := 0
		if item.Damage != nil {
			damage = *item.Damage
		}
		color := constants.POTION_COLORS[damage]
		if color == "" {
			color = constants.POTION_COLORS[15] // Uncraftable potion
		}

		var potionType string
		if damage&16384 != 0 {
			potionType = "splash"
		} else {
			potionType = "normal"
		}

		processedItem.Texture = fmt.Sprintf("%s/api/potion/%s/%s", utility.GetDomain(), potionType, color)
	}

	if item.Count != nil && *item.Count > 1 {
		processedItem.Count = item.Count
	}

	if processedItem.Texture == "" {
		numericId := 0
		if item.ID != nil {
			numericId = *item.ID
		}

		damage := 0
		if item.Damage != nil {
			damage = *item.Damage
		}

		itemId := mbr.GetVanillaItemId(mbr.ItemModel{
			NumericId:  numericId,
			ItemDamage: damage,
		})
		itemModel := ""
		if item.Tag != nil {
			itemModel = strings.TrimSpace(item.Tag.ItemModel)
		}
		if itemModel != "" {
			itemId = strings.TrimPrefix(strings.ToLower(itemModel), "minecraft:")
		}

		skyblockId := ""
		if item.Tag != nil && item.Tag.ExtraAttributes != nil {
			skyblockId = item.Tag.ExtraAttributes.Id
		}

		if isProcessedSkullItem(item, numericId, itemModel, itemId) {
			textureID := ""
			if item.Tag.SkullOwner != nil && len(item.Tag.SkullOwner.Properties.Textures) > 0 {
				textureID = utility.GetSkinHash(item.Tag.SkullOwner.Properties.Textures[0].Value)
			}

			minecraftID := strings.TrimSpace(itemModel)
			if minecraftID == "" && itemId != "" {
				minecraftID = "minecraft:" + strings.TrimPrefix(itemId, "minecraft:")
			}

			appliedTexture := lib.ApplyTextureInput(lib.ItemTextureInput{
				ID:           minecraftID,
				ItemModel:    itemModel,
				SkyBlockID:   skyblockId,
				NumericID:    numericId,
				Damage:       damage,
				Texture:      textureID,
				DisplayColor: item.Tag.Display.Color,
				SkullOwner:   item.Tag.SkullOwner,
				Tag:          item.Tag,
			}, textureCtx)
			isCustomPackTexture := appliedTexture.TexturePack != "" && !strings.EqualFold(appliedTexture.TexturePack, "vanilla")
			isHeadTexture := strings.Contains(appliedTexture.Texture, "/api/head/")
			isCachedRenderedTexture := strings.Contains(appliedTexture.Texture, "/cache/rendered/")
			_, apiItemExists := constants.GetItem(skyblockId)
			useNEUItemEndpoint := false
			if skyblockId != "" && !apiItemExists && len(textureCtx.EnabledPackIDs) > 0 {
				_, neuItemErr := notenoughupdates.GetItem(skyblockId)
				useNEUItemEndpoint = neuItemErr == nil
			}
			if isCustomPackTexture || isCachedRenderedTexture || (isHeadTexture && !useNEUItemEndpoint) {
				processedItem.Texture = appliedTexture.Texture
				processedItem.TexturePack = appliedTexture.TexturePack
			}
		}

		textureIdentifier := strings.TrimSpace(skyblockId)
		if processedItem.Texture == "" && textureIdentifier == "" {
			textureIdentifier = strings.TrimPrefix(strings.TrimSpace(itemModel), "minecraft:")
		}
		if processedItem.Texture == "" && textureIdentifier == "" {
			textureIdentifier = strings.TrimSpace(itemId)
		}
		if processedItem.Texture == "" && textureIdentifier != "" {
			processedItem.Texture = fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), textureIdentifier)
		}
	}

	if item.ContainsItems != nil {
		containerValue := 0.0
		for _, containedItem := range item.ContainsItems {
			if containedItem != nil && containedItem.Price > 0 {
				containerValue += containedItem.Price
			}
		}

		if containerValue > 0 {
			processedItem.Lore = append(processedItem.Lore, "", fmt.Sprintf("§7Container Value: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(containerValue)), utility.FormatNumber(containerValue)))
		}

		processedItem.ContainsItems = processItems(item.ContainsItems, source, neuItemCache, textureCtx)
	}

	if item.Price > 0 {
		processedItem.Lore = append(processedItem.Lore, "", fmt.Sprintf("§7Item Value: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(item.Price)), utility.FormatNumber(item.Price)))
	}

	// TODO: add cake bag & legacy backpack support

	return processedItem
}

func isProcessedSkullItem(item *skycrypttypes.Item, numericID int, itemModel string, itemID string) bool {
	if item != nil && item.Tag != nil && item.Tag.SkullOwner != nil {
		return true
	}
	if numericID == 397 {
		return true
	}

	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemModel)), "minecraft:") {
	case "player_head", "zombie_head", "skeleton_skull", "wither_skeleton_skull", "creeper_head", "dragon_head", "piglin_head":
		return true
	}

	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemID)), "minecraft:") {
	case "player_head", "zombie_head", "skeleton_skull", "wither_skeleton_skull", "creeper_head", "dragon_head", "piglin_head":
		return true
	default:
		return false
	}
}

func getNEUItemWiki(itemID string, neuItemCache map[string]models.NEUItem) ([]string, bool) {
	if itemID == "" {
		return nil, false
	}
	if NEUItem, ok := neuItemCache[itemID]; ok {
		return NEUItem.Wiki, len(NEUItem.Wiki) > 0
	}
	wiki, ok := notenoughupdates.GetItemWiki(itemID)
	neuItemCache[itemID] = models.NEUItem{Wiki: wiki}
	return wiki, ok && len(wiki) > 0
}

func selectWikiLink(wiki []string) *string {
	if len(wiki) == 0 {
		return nil
	}
	if len(wiki) == 1 {
		if !strings.HasPrefix(wiki[0], "https://wiki.hypixel.net/") {
			return &wiki[0]
		}
		return nil
	}
	if strings.HasPrefix(wiki[0], "https://wiki.hypixel.net/") {
		return &wiki[1]
	}
	return &wiki[0]
}

func ProcessSacks(items []models.ProcessedItem, sackContents map[string]int) []models.ProcessedItem {
	prices, _ := skyhelpernetworthgo.GetPrices(true, 0, 0)
	sacksConstants := notenoughupdates.Constants().Sacks

	for i := range items {
		sackData := sacksConstants[GetId(items[i])]
		if sackData == nil {
			continue
		}

		totalValue := 0.0
		for _, rawItemId := range sackData {
			NEUItem, err := notenoughupdates.GetItem(rawItemId)
			if err != nil {
				continue
			}

			itemId := rawItemId
			if NEUItem.NBT.ItemModel != "" {
				itemId = strings.Replace(NEUItem.NBT.ItemModel, "minecraft:", "", 1)
			}

			itemTexture := fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), itemId)
			if NEUItem.NBT.ExtraAttributes != nil {
				itemTexture = fmt.Sprintf("%s/api/item/%s", utility.GetDomain(), NEUItem.NBT.ExtraAttributes.Id)
			}

			itemAmount := sackContents[rawItemId]
			// Clip so appends copy instead of writing into the cached NEU item's backing array.
			lore := slices.Clip(NEUItem.Lore)
			if itemAmount > 1 {
				lore = append(lore, "", fmt.Sprintf("§7Amount: §c%s", utility.AddCommas(itemAmount)))
			}

			// Networth counts single items too, so the sack value does as well.
			if itemAmount > 0 {
				itemPrice := prices[rawItemId]
				if itemPrice > 0 {
					totalPrice := float64(itemAmount) * itemPrice
					totalValue += totalPrice

					lore = append(lore, "", fmt.Sprintf("§7Unit Price: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(itemPrice)), utility.FormatNumber(itemPrice)))
					lore = append(lore, "", fmt.Sprintf("§7Total Value: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(totalPrice)), utility.FormatNumber(totalPrice)))
				}
			}

			rarity := ""
			if itemData, ok := constants.GetItem(rawItemId); ok {
				rarity = itemData.Rarity
			}

			items[i].ContainsItems = append(items[i].ContainsItems, models.ProcessedItem{
				DisplayName: NEUItem.Name,
				Rarity:      rarity,
				Texture:     itemTexture,
				Lore:        lore,
				Count:       &itemAmount,
			})
		}

		if totalValue > 0 {
			items[i].Lore = append(items[i].Lore, "", fmt.Sprintf("§7Sack Contents Value: §6%s Coins §7(§6%s§7)", utility.AddCommas(int(totalValue)), utility.FormatNumber(totalValue)))
		}
	}

	return items
}

// armorColor is the color shown in a leather piece's lore, or "" for none. Unless armor hex colors are enabled, an
// undyed piece never shows its own color, so exotics can't be found by scraping: it shows its item's default color, or
// says the color is hidden when the item has none. Either way every undyed piece of an item looks the same, bleached
// exotics (which have no color tag) included.
func armorColor(displayColor int, leather bool, dyeItem string, id string, hexEnabled bool) string {
	// Other items have no color tag to hide, though some (chainmail, hay blocks) have a default color.
	if displayColor == 0 && !leather {
		return ""
	}
	if !hexEnabled && dyeItem == "" {
		if itemData, ok := constants.GetItem(id); ok && itemData.Color != "" {
			return "#" + itemData.Color
		}
		return "§8Hidden (no default color)"
	}
	if displayColor == 0 {
		return ""
	}
	return fmt.Sprintf("#%06X", displayColor)
}
