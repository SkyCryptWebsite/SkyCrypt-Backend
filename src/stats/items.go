package stats

import (
	"encoding/json"
	"fmt"
	"skycrypt/src/utility"
	"strings"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
)

// decodeInventories decodes inventories and sets the price of their items, in parallel. When pricing crashes on an
// item, only that item goes without a price. An unreadable inventory is empty.
func decodeInventories(inventories skyhelpernetworthgo.SpecifiedInventory) map[string][]*skycrypttypes.Item {
	output := make(map[string][]*skycrypttypes.Item, len(inventories))
	err := withoutPanic(func() error {
		result, err := skyhelpernetworthgo.CalculateFromSpecifiedInventories(inventories, skyhelpernetworthgo.NetworthOptions{
			IncludeItemData:  true,
			KeepInvalidItems: true,
		}.ToInternal())
		if err != nil {
			return err
		}
		for inventoryId := range inventories {
			items := []*skycrypttypes.Item{}
			if inventory := result.Types[inventoryId]; inventory != nil {
				for _, item := range inventory.Items {
					if item.ItemData != nil {
						item.ItemData.Price = item.Price
					}
					items = append(items, item.ItemData)
				}
			}
			output[inventoryId] = items
		}
		return nil
	})
	if err != nil {
		fmt.Printf("[INVENTORY] pricing the inventories together failed, pricing each item on its own: %v\n", err)
		return decodeOneByOne(inventories, itemPricer())
	}
	return output
}

func decodeOneByOne(inventories skyhelpernetworthgo.SpecifiedInventory, price func(*skycrypttypes.Item) float64) map[string][]*skycrypttypes.Item {
	output := make(map[string][]*skycrypttypes.Item, len(inventories))
	for inventoryId, encoded := range inventories {
		output[inventoryId] = []*skycrypttypes.Item{}
		err := withoutPanic(func() error {
			decoded, err := utility.DecodeInventory(&encoded.Data)
			if err == nil {
				output[inventoryId] = append(output[inventoryId], decoded.Items...)
			}
			return err
		})
		if err != nil {
			fmt.Printf("[INVENTORY] could not read %s: %v\n", inventoryId, err)
			continue
		}
		for slot, item := range output[inventoryId] {
			if item == nil || item.Tag == nil || item.Tag.ExtraAttributes == nil {
				continue
			}
			if err := withoutPanic(func() error { item.Price = price(item); return nil }); err != nil {
				fmt.Printf("[INVENTORY] no price for %s in %s slot %d: %v\n", item.Tag.ExtraAttributes.Id, inventoryId, slot, err)
			}
		}
	}
	return output
}

// itemPricer returns the price of one item, as the networth module calculates it for a whole inventory. Everything is
// 0 while the prices or Hypixel's item list aren't available.
func itemPricer() func(*skycrypttypes.Item) float64 {
	prices, err := skyhelpernetworthgo.GetPrices(true, 5*60, 1)
	if err == nil {
		_, err = skyhelpernetworthgo.GetItems(true, 12*60*60, 1)
	}
	if err != nil {
		fmt.Printf("[INVENTORY] no prices: %v\n", err)
		return func(*skycrypttypes.Item) float64 { return 0 }
	}

	calculator := skyhelpernetworthgo.NewCalculatorService()
	options := skyhelpernetworthgo.NetworthOptions{}
	return func(item *skycrypttypes.Item) float64 {
		if petInfo := item.Tag.ExtraAttributes.PetInfo; petInfo != "" {
			var pet skycrypttypes.Pet
			if err := json.Unmarshal([]byte(petInfo), &pet); err != nil {
				return 0
			}
			priced := calculator.NewSkyBlockPetCalculator(&pet, prices, options)
			calculator.CalculatePet(priced)
			return priced.Price + priced.BasePrice
		}
		priced := calculator.NewSkyBlockItemCalculator(item, prices, options)
		calculator.CalculateItem(priced)
		return priced.GetPrice()
	}
}

// withoutPanic returns a panic in f as an error.
func withoutPanic(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return f()
}

func GetRawInventory(userProfile *skycrypttypes.Member, inventoryId string) string {
	switch inventoryId {
	case "inventory":
		return userProfile.Inventory.Inventory.Data
	case "enderchest":
		return userProfile.Inventory.Enderchest.Data
	case "personal_vault":
		return userProfile.Inventory.PersonalVault.Data
	case "sacks":
		return userProfile.Inventory.BagContents.SacksBag.Data
	case "rift_inventory":
		return userProfile.Rift.Inventory.Inventory.Data
	case "rift_enderchest":
		return userProfile.Rift.Inventory.Enderchest.Data
	case "potion_bag":
		return userProfile.Inventory.BagContents.PotionBag.Data
	case "talisman_bag":
		return userProfile.Inventory.BagContents.TalismanBag.Data
	case "fishing_bag":
		return userProfile.Inventory.BagContents.FishingBag.Data
	case "quiver":
		return userProfile.Inventory.BagContents.Quiver.Data
	}

	return ""
}

// assembleBackpacks puts each decoded backpack inside its icon item, indexed by backpack slot. decoded maps
// "backpack_<n>" and "backpack_icon_<n>" to their items.
func assembleBackpacks(decoded map[string][]*skycrypttypes.Item) []*skycrypttypes.Item {
	maxIndex := -1
	for inventoryId := range decoded {
		if strings.HasPrefix(inventoryId, "backpack_") && !strings.Contains(inventoryId, "icon") {
			backpackIndex := strings.Split(inventoryId, "_")[1]
			index := 0
			if _, err := fmt.Sscanf(backpackIndex, "%d", &index); err != nil {
				continue
			}
			if index > maxIndex {
				maxIndex = index
			}
		}
	}

	output := make([]*skycrypttypes.Item, maxIndex+1)
	for inventoryId, items := range decoded {
		if strings.HasPrefix(inventoryId, "backpack_") && !strings.Contains(inventoryId, "icon") {
			backpackIndex := strings.Split(inventoryId, "_")[1]
			index := 0
			if _, err := fmt.Sscanf(backpackIndex, "%d", &index); err != nil {
				continue
			}

			backpackIcon, iconExists := decoded[fmt.Sprintf("backpack_icon_%s", backpackIndex)]
			if iconExists && len(backpackIcon) > 0 {
				backpackIcon[0].ContainsItems = items
				output[index] = backpackIcon[0]
			} else {
				fmt.Printf("No icon found for backpack %s\n", backpackIndex)
			}
		}
	}

	return output
}

// GetInventories returns the items of each inventory, with their prices.
func GetInventories(useProfile *skycrypttypes.Member, inventoryIds []string) map[string][]*skycrypttypes.Item {
	output := make(map[string][]*skycrypttypes.Item, len(inventoryIds))
	if useProfile.Inventory == nil {
		for _, inventoryId := range inventoryIds {
			output[inventoryId] = []*skycrypttypes.Item{}
		}
		return output
	}

	specified := skyhelpernetworthgo.SpecifiedInventory{}
	for _, inventoryId := range inventoryIds {
		if inventoryId == "backpack" {
			for backpackId, backpackData := range useProfile.Inventory.Backpack {
				specified["backpack_"+backpackId] = skycrypttypes.EncodedItems{Data: backpackData.Data}
			}
			for backpackIconId, backpackIconData := range useProfile.Inventory.BackpackIcons {
				specified["backpack_icon_"+backpackIconId] = skycrypttypes.EncodedItems{Data: backpackIconData.Data}
			}
			continue
		}
		specified[inventoryId] = skycrypttypes.EncodedItems{Data: GetRawInventory(useProfile, inventoryId)}
	}

	decoded := decodeInventories(specified)
	for _, inventoryId := range inventoryIds {
		if inventoryId == "backpack" {
			output[inventoryId] = assembleBackpacks(decoded)
		} else {
			output[inventoryId] = decoded[inventoryId]
		}
	}
	return output
}
