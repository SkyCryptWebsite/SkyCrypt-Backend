package store

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHidingAPlayer(t *testing.T) {
	ctx := testDatabase(t)
	testRedis(t, ctx)
	posts := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		posts <- string(body)
	}))
	defer server.Close()
	t.Setenv("DISCORD_WEBHOOK", server.URL)
	posted := func(want string) {
		t.Helper()
		select {
		case got := <-posts:
			if !strings.Contains(got, want) || !strings.Contains(got, bob) {
				t.Errorf("posted %s, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%q wasn't posted", want)
		}
	}

	body := `{"success":true,"profiles":[` + profileJSON(coop, "Apple", "", true, map[string]string{alice: bigMember, bob: smallMember}) + `]}`
	if err := storeProfiles(ctx, alice, []byte(body), time.Now()); err != nil {
		t.Fatal(err)
	}
	// Doing it again changes nothing, so it isn't posted again.
	for range 2 {
		if err := HidePlayer(ctx, bob, "cheating"); err != nil {
			t.Fatal(err)
		}
	}
	posted("cheating")
	if got := rankedUUIDs(board(t, ctx, "bestiary:kills:zombie", "all")); !equal(got, []string{alice}) {
		t.Errorf("after hiding bob: %v", got)
	}
	if hidden, err := HiddenPlayers(ctx); err != nil || len(hidden) != 1 || hidden[0].UUID != bob || hidden[0].Reason != "cheating" {
		t.Errorf("hidden = %+v, %v", hidden, err)
	}

	for range 2 {
		if err := UnhidePlayer(ctx, bob); err != nil {
			t.Fatal(err)
		}
	}
	posted("is back on the leaderboards")
	if got := rankedUUIDs(board(t, ctx, "bestiary:kills:zombie", "all")); !equal(got, []string{bob, alice}) {
		t.Errorf("after unhiding bob: %v", got)
	}
	select {
	case extra := <-posts:
		t.Errorf("posted twice: %s", extra)
	case <-time.After(200 * time.Millisecond):
	}
}
