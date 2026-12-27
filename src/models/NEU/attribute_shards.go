package neu

type FormattedShard struct {
	Texture      string
	Name         string
	AbilityName  string
	Lore         []string
	Rarity       string
	Family       []string
	ShardID      string
	ShardStackId string
	ShardOwnedId string
	BazaarName   string
}

type AttributeShardRaw struct {
	BazaarName   string   `json:"bazaarName"`
	DisplayName  string   `json:"displayName"`
	Rarity       string   `json:"rarity"`
	InternalName string   `json:"internalName"`
	AbilityName  string   `json:"abilityName"`
	Family       []string `json:"family"`
	ShardId      string   `json:"shardId"`
}

type AttributeShardsRaw struct {
	Attributes         []AttributeShardRaw `json:"attributes"`
	Level              map[string][]int    `json:"attribute_levelling"`
	UnconsumableShards []string            `json:"unconsumable_attributes"`
}

type FormattedShards struct {
	Shards             []FormattedShard
	Level              map[string][]int
	UnconsumableShards []string
}
