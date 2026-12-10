package hypixelsync

import (
	"fmt"
	"strings"
	"sync"
)

// outcome is what became of one received item.
type outcome int

const (
	// outcomeStored means the store took the item. It may have kept newer data it already had.
	outcomeStored outcome = iota
	outcomeTooOld
	outcomeUnsuccessful
	outcomeFailed
	outcomeCount
)

var outcomeNames = [outcomeCount]string{"stored", "older than 24h", "success: false", "failed"}

// receiveStats counts received items by endpoint and outcome between summaries. Only the parent's workers write it.
type receiveStats struct {
	mu     sync.Mutex
	counts map[string]*[outcomeCount]int
}

var stats = &receiveStats{}

func (s *receiveStats) record(endpoint string, result outcome) {
	if endpoint == "" {
		endpoint = "unreadable"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.counts == nil {
		s.counts = map[string]*[outcomeCount]int{}
	}
	row := s.counts[endpoint]
	if row == nil {
		row = &[outcomeCount]int{}
		s.counts[endpoint] = row
	}
	row[result]++
}

// summary returns the counts since the last call and resets them; it is empty when nothing came in.
// For example: "stored 130 (skyblock/profiles 100, player 30), failed 1 (skyblock/garden 1)".
func (s *receiveStats) summary() string {
	s.mu.Lock()
	counts := s.counts
	s.counts = nil
	s.mu.Unlock()
	if len(counts) == 0 {
		return ""
	}

	var parts []string
	for result := range outcomeCount {
		total := 0
		var byEndpoint []string
		for _, name := range endpointOrder(counts) {
			if n := counts[name][result]; n > 0 {
				total += n
				byEndpoint = append(byEndpoint, fmt.Sprintf("%s %d", name, n))
			}
		}
		if total > 0 {
			parts = append(parts, fmt.Sprintf("%s %d (%s)", outcomeNames[result], total, strings.Join(byEndpoint, ", ")))
		}
	}
	return strings.Join(parts, ", ")
}

// endpointOrder lists the known endpoints first, in their usual order, then anything else.
func endpointOrder[V any](counts map[string]V) []string {
	order := make([]string, 0, len(counts))
	for _, e := range endpoints {
		if _, ok := counts[e.name]; ok {
			order = append(order, e.name)
		}
	}
	if _, ok := counts["unreadable"]; ok {
		order = append(order, "unreadable")
	}
	return order
}

// countByEndpoint describes a batch, for example "skyblock/profiles 120, player 40".
func countByEndpoint(items []Item) string {
	if len(items) == 0 {
		return "empty"
	}
	counts := map[string]int{}
	for i := range items {
		counts[items[i].Endpoint]++
	}
	parts := make([]string, 0, len(counts))
	for _, name := range endpointOrder(counts) {
		parts = append(parts, fmt.Sprintf("%s %d", name, counts[name]))
	}
	return strings.Join(parts, ", ")
}

func formatBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
