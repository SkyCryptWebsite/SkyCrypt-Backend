package neu

type customPetLeveling struct {
	PetLevels    []int           `json:"pet_levels,omitempty"`
	MaxLevel     int             `json:"max_level,omitempty"`
	RarityOffset map[string]*int `json:"rarity_offset,omitempty"`
}

type Pets struct {
	PetRarityOffset   map[string]*int              `json:"pet_rarity_offset"`
	PetLevels         []int                        `json:"pet_levels"`
	CustomPetLeveling map[string]customPetLeveling `json:"custom_pet_leveling"`
}
