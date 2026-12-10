// Package hypixelsync shares Hypixel responses with partner sites so both keep their stored profiles and
// leaderboards current without asking Hypixel twice. Fresh responses SkyCrypt fetches are sent to partners in
// batches; batches a partner sends are stored like our own fetches. Received data is never sent on, so it can't
// travel back to the partner it came from.
//
// Partner endpoints and keys come from HYPIXEL_DATA_SYNC and are never written into code.
package hypixelsync

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
)

// Project is one partner, in the same shape as the partners' own sync config. Key authenticates both directions: it is
// sent with our batches and must come with theirs.
type Project struct {
	Name          string   `json:"Name"`
	Endpoint      string   `json:"Endpoint"`
	Key           string   `json:"Key"`
	Send          bool     `json:"Send"`
	Receive       bool     `json:"Receive"`
	SendEndpoints []string `json:"SendEndpoints"`
}

// endpoint ties a Hypixel endpoint name used on the wire to the Redis key prefix SkyCrypt caches it under and the
// query field that names what was fetched.
type endpoint struct {
	name  string
	kind  string
	query string
}

var endpoints = []endpoint{
	{name: "player", kind: "player", query: "uuid"},
	{name: "skyblock/profiles", kind: "profiles", query: "uuid"},
	{name: "skyblock/garden", kind: "garden", query: "profile"},
	{name: "skyblock/museum", kind: "museum", query: "profile"},
}

func endpointByName(name string) (endpoint, bool) {
	for _, e := range endpoints {
		if e.name == name {
			return e, true
		}
	}
	return endpoint{}, false
}

func endpointByKind(kind string) (endpoint, bool) {
	for _, e := range endpoints {
		if e.kind == kind {
			return e, true
		}
	}
	return endpoint{}, false
}

func (p *Project) sends(name string) bool {
	return p.Send && slices.Contains(p.SendEndpoints, name)
}

const defaultReceivePath = "/api/internal/sync/hypixel"

var (
	loadOnce sync.Once
	projects []Project
)

// Projects returns the configured partners. A bad HYPIXEL_DATA_SYNC turns the sync off instead of stopping startup.
func Projects() []Project {
	loadOnce.Do(func() {
		raw := strings.TrimSpace(os.Getenv("HYPIXEL_DATA_SYNC"))
		if raw == "" {
			return
		}
		parsed, err := parseProjects(raw)
		if err != nil {
			fmt.Printf("[HYPIXELSYNC] HYPIXEL_DATA_SYNC is invalid, data sync is off: %v\n", err)
			return
		}
		projects = parsed
	})
	return projects
}

// setProjects replaces the configuration; tests use it.
func setProjects(list []Project) {
	loadOnce.Do(func() {})
	projects = list
}

func parseProjects(raw string) ([]Project, error) {
	var list []Project
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("expected a JSON array of projects: %w", err)
	}
	seen := make(map[string]bool, len(list))
	for i := range list {
		p := &list[i]
		p.Name = strings.TrimSpace(p.Name)
		p.Key = strings.TrimSpace(p.Key)
		p.Endpoint = strings.TrimSpace(p.Endpoint)
		if p.Name == "" {
			return nil, fmt.Errorf("project %d has no Name", i)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("project %q is listed twice", p.Name)
		}
		seen[p.Name] = true
		if p.Key == "" {
			return nil, fmt.Errorf("project %q has no Key", p.Name)
		}
		if p.Send {
			u, err := url.Parse(p.Endpoint)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return nil, fmt.Errorf("project %q sends but its Endpoint is not an http(s) URL", p.Name)
			}
			if len(p.SendEndpoints) == 0 {
				for _, e := range endpoints {
					p.SendEndpoints = append(p.SendEndpoints, e.name)
				}
			}
			for _, name := range p.SendEndpoints {
				if _, ok := endpointByName(name); !ok {
					return nil, fmt.Errorf("project %q has unknown SendEndpoints entry %q", p.Name, name)
				}
			}
		}
	}
	return list, nil
}

// ReceiveEnabled reports whether any partner may send us batches.
func ReceiveEnabled() bool {
	for _, p := range Projects() {
		if p.Receive {
			return true
		}
	}
	return false
}

// ReceivePath is where the receive route is served.
func ReceivePath() string {
	if path := strings.TrimSpace(os.Getenv("HYPIXEL_DATA_SYNC_PATH")); strings.HasPrefix(path, "/") {
		return path
	}
	return defaultReceivePath
}

var errNoKey = errors.New("missing or invalid API-KEY")

// receivingProject returns the receiving partner whose key matches. Every key is compared, so the time taken
// doesn't reveal which one came close.
func receivingProject(key string) (*Project, error) {
	if key == "" {
		return nil, errNoKey
	}
	var match *Project
	list := Projects()
	for i := range list {
		if list[i].Receive && subtle.ConstantTimeCompare([]byte(key), []byte(list[i].Key)) == 1 {
			match = &list[i]
		}
	}
	if match == nil {
		return nil, errNoKey
	}
	return match, nil
}
