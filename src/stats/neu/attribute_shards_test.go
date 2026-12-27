package neustats

import (
	"errors"
	"testing"

	"skycrypt/src/models"
	neu "skycrypt/src/models/NEU"
)

func TestShardWithoutItemFile(t *testing.T) {
	raw := neu.AttributeShardsRaw{Attributes: []neu.AttributeShardRaw{{InternalName: "ATTRIBUTE_SHARD_MISSING;1"}}}
	got := FormatAttributeShards(raw, func(string) (models.NEUItem, error) {
		return models.NEUItem{}, errors.New("no such file")
	})
	if len(got.Shards) != 1 || got.Shards[0].Lore != nil {
		t.Fatalf("shards = %+v, want one without lore", got.Shards)
	}
}
