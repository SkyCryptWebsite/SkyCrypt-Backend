package models

import skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"

type HypixelMuseumResponse struct {
	Success bool                             `json:"success"`
	Cause   string                           `json:"cause,omitempty"`
	Members map[string]*skycrypttypes.Museum `json:"members"`
}

type MuseumInventoryItem struct {
	ProcessedItem
	Position      int    `json:"position"`
	ProgressType  string `json:"progress_type"`
	InventoryType string `json:"inventory_type,omitempty"`
}

type ProcessedMuseumItem struct {
	Items           []ProcessedItem `json:"items"`
	Missing         bool            `json:"missing"`
	DonatedAsAChild bool            `json:"donated_as_a_child"`
	SkyblockID      string          `json:"id"`
}

type DecodedMuseumItems struct {
	Items   map[string]ProcessedMuseumItem `json:"items"`
	Special []ProcessedMuseumItem          `json:"special"`
	Value   int64                          `json:"value"`
}

type MuseumStats struct {
	Amount int `json:"amount"`
	Total  int `json:"total"`
}

type MuseumSpecialStats struct {
	Amount int `json:"amount"`
}

type MuseumResult struct {
	Value        int64                          `json:"value"`
	Appraisal    bool                           `json:"appraisal"`
	Total        MuseumStats                    `json:"total"`
	Categories   map[string]MuseumStats         `json:"categories"`
	Special      MuseumSpecialStats             `json:"special"`
	Items        map[string]ProcessedMuseumItem `json:"items"`
	SpecialItems []ProcessedMuseumItem          `json:"specialItems"`
}
