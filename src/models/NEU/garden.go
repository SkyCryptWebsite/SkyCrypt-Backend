package neu

type NEUGardenRaw struct {
	GardenExperience  []int                    `json:"garden_exp"`
	CropMilestones    map[string][]int         `json:"crop_milestones"`
	Visitors          map[string]string        `json:"visitors"`
	Plots             map[string]NEUPlotLayout `json:"plots"`
	CropUpgrades      []int                    `json:"crop_upgrades"`
	ComposterTooltips map[string]string        `json:"composter_tooltips"`
	BarnSkins         map[string]*BarnSkin     `json:"barn"`
}

type NEUPlotLayout struct {
	Name string `json:"name"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
}

type NEUGarden struct {
	GardenExperience  map[int]int
	CropMilestones    map[string]map[int]int
	Visitors          map[string]string
	Plots             map[string]string
	SortedPlots       []string
	MaxVisitors       map[string]int
	CropUpgrades      map[int]int
	ComposterUpgrades []string
	BarnSkins         map[string]*BarnSkin
}

type BarnSkin struct {
	Name   string `json:"name"`
	ItemId string `json:"item"`
}
