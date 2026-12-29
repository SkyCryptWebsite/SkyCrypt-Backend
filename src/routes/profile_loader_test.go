package routes

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"skycrypt/src/api"
	"skycrypt/src/models"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
)

// Hypixel leaves out a member's "profile" object for some players, and the builders read through it.
func TestMemberWithoutProfileObject(t *testing.T) {
	data := &profileData{
		Mowojang: &models.MowojangResponse{UUID: "uuid"},
		Profile:  &skycrypttypes.Profile{Members: map[string]skycrypttypes.Member{"uuid": {}}},
	}
	if data.Member().Profile == nil {
		t.Fatal("Member() has no profile object")
	}
	if data.Profile.Members["uuid"].Profile != nil {
		t.Fatal("Member() changed the shared profile")
	}
}

func TestMemberUUIDSpellings(t *testing.T) {
	const want = "4855c53ee4fb4100997600a92fc50984"
	for _, given := range []string{want, "4855C53EE4FB4100997600A92FC50984", "4855c53e-e4fb-4100-9976-00a92fc50984"} {
		if got, err := memberUUID(t.Context(), given); err != nil || got != want {
			t.Errorf("memberUUID(%q) = %q, %v", given, got, err)
		}
	}
}

// fakeHypixel answers with one profile and its museum, and holds the profile back until a museum was asked for.
type fakeHypixel struct {
	uuid, profileID string

	mu      sync.Mutex
	museums []string
	asked   chan struct{}
	waited  bool
}

func (f *fakeHypixel) RoundTrip(req *http.Request) (*http.Response, error) {
	var body string
	switch req.URL.Path {
	case "/v2/skyblock/profiles":
		select {
		case <-f.asked:
		case <-time.After(300 * time.Millisecond):
			f.mu.Lock()
			f.waited = true
			f.mu.Unlock()
		}
		body = fmt.Sprintf(`{"success":true,"profiles":[{"profile_id":%q,"cute_name":"Papaya","selected":true,"members":{%q:{}}}]}`, f.profileID, f.uuid)
	case "/v2/skyblock/museum":
		id := req.URL.Query().Get("profile")
		f.mu.Lock()
		f.museums = append(f.museums, id)
		if len(f.museums) == 1 {
			close(f.asked)
		}
		f.mu.Unlock()
		body = `{"success":true,"members":{}}`
		if id == f.profileID {
			body = fmt.Sprintf(`{"success":true,"members":{%q:{"value":7}}}`, f.uuid)
		}
	default:
		return nil, fmt.Errorf("unexpected request for %s", req.URL.Path)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestMuseumStartsBeforeTheProfileArrives(t *testing.T) {
	t.Setenv("HYPIXEL_API_KEY", "test")
	originalClient, originalLookup := api.HTTPClient, lookupProfileID
	t.Cleanup(func() { api.HTTPClient, lookupProfileID = originalClient, originalLookup })

	// Parsed answers are kept for a moment, so every case is another player and profile.
	id := func(i int) string { return fmt.Sprintf("4efd7cae-fe8a-4c85-b7fc-%012x", i) }
	const wrong = "11111111-fe8a-4c85-b7fc-5ce52f239b11"
	for i, test := range []struct {
		name, given, stored string
		museums             []string
		waits               bool
	}{
		{name: "profile ID with dashes", given: id(0), museums: []string{id(0)}},
		{name: "profile ID without dashes", given: strings.ReplaceAll(id(1), "-", ""), museums: []string{id(1)}},
		{name: "profile name", given: "papaya", stored: id(2), museums: []string{id(2)}},
		{name: "selected profile", stored: id(3), museums: []string{id(3)}},
		{name: "name that moved to another profile", given: "Papaya", stored: wrong, museums: []string{wrong, id(4)}},
		{name: "unknown name", given: "Papaya", museums: []string{id(5)}, waits: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			uuid := fmt.Sprintf("%032x", 0xabc000+i)
			hypixel := &fakeHypixel{uuid: uuid, profileID: id(i), asked: make(chan struct{})}
			api.HTTPClient = &http.Client{Transport: hypixel}
			lookupProfileID = func(context.Context, string, string) (string, bool) { return test.stored, test.stored != "" }

			data, err := loadProfileData(t.Context(), &models.MowojangResponse{UUID: uuid, Name: "Someone"}, test.given, profileParts{museum: true})
			if err != nil {
				t.Fatal(err)
			}
			if data.Museum() == nil || data.Museum().Value != 7 {
				t.Errorf("museum = %+v, want the profile's own", data.Museum())
			}
			if !slices.Equal(hypixel.museums, test.museums) {
				t.Errorf("asked for museums %v, want %v", hypixel.museums, test.museums)
			}
			if hypixel.waited != test.waits {
				t.Errorf("museum waited for the profile = %v, want %v", hypixel.waited, test.waits)
			}
		})
	}
}
