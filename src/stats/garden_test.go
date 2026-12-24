package stats

import (
	"fmt"
	"slices"
	"testing"
)

func TestHasAdjacentUnlocked(t *testing.T) {
	// Named by grid slot, so the barn's slot 12 is missing.
	plots := make([]string, 0, 24)
	for slot := range 25 {
		if slot != barnSlot {
			plots = append(plots, fmt.Sprint(slot))
		}
	}

	tests := []struct {
		unlocked []string
		want     []string
	}{
		{nil, []string{"7", "11", "13", "17"}},                        // only the barn's neighbours
		{[]string{"4"}, []string{"3", "7", "9", "11", "13", "17"}},    // a corner doesn't wrap to the next row
		{[]string{"18"}, []string{"7", "11", "13", "17", "19", "23"}}, // past the barn; 13 and 17 touch both
		{[]string{"20"}, []string{"7", "11", "13", "15", "17", "21"}},
	}
	for _, test := range tests {
		var got []string
		for index, plot := range plots {
			if hasAdjacentUnlocked(plots, test.unlocked, index) {
				got = append(got, plot)
			}
		}
		if !slices.Equal(sorted(got), sorted(test.want)) {
			t.Errorf("unlocked %v: adjacent %v, want %v", test.unlocked, got, test.want)
		}
	}
}

func sorted(values []string) []string {
	return slices.Sorted(slices.Values(values))
}
