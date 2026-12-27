package models

import (
	neu "skycrypt/src/models/NEU"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

type NEUItem struct {
	MinecraftId string            `json:"itemid,omitempty"`
	Name        string            `json:"displayname,omitempty"`
	Damage      int               `json:"damage,omitempty"`
	Lore        []string          `json:"lore,omitempty"`
	NEUId       string            `json:"internalname,omitempty"`
	NBT         skycrypttypes.Tag `json:"nbttag"`
	Wiki        []string          `json:"info,omitempty"`
}

type RawNEUItem struct {
	MinecraftId string   `json:"itemid,omitempty"`
	Name        string   `json:"displayname,omitempty"`
	Damage      int      `json:"damage,omitempty"`
	Lore        []string `json:"lore,omitempty"`
	NEUId       string   `json:"internalname,omitempty"`
	NBT         string   `json:"nbttag"`
	Wiki        []string `json:"info,omitempty"`
}

type NEUConstant struct {
	PetNums            neu.PetNums
	Pets               neu.Pets
	Bestiary           neu.BestiaryConstants
	Garden             neu.NEUGarden
	HeartOfTheMountain neu.HOTMConstants
	HeartOfTheForest   neu.HOTFConstants
	AttributeShards    neu.FormattedShards
	Sacks              neu.FormattedSack
	MaxEnchants        []string
}
