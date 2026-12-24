package stats

import "testing"

func TestAbilityLevelForAddsUpLevelCosts(t *testing.T) {
	legendary := []int{1, 1, 1, 2, 2, 2, 3, 3, 4, 5}
	tests := []struct {
		name   string
		table  []int
		amount int
		want   int
	}{
		{name: "nothing syphoned", table: legendary, amount: 0, want: 0},
		{name: "one shard is level one", table: legendary, amount: 1, want: 1},
		{name: "between two levels", table: legendary, amount: 4, want: 3},
		{name: "exactly enough for the next level", table: legendary, amount: 5, want: 4},
		{name: "one short of the last level", table: legendary, amount: 23, want: 9},
		{name: "maxed", table: legendary, amount: 24, want: 10},
		{name: "more than the maximum", table: legendary, amount: 100, want: 10},
		{name: "unknown rarity", table: nil, amount: 5, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := abilityLevelFor(tt.table, tt.amount); got != tt.want {
				t.Fatalf("abilityLevelFor(%d) = %d, want %d", tt.amount, got, tt.want)
			}
		})
	}
}
