package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"skycrypt/src/models"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func TestUniqueUnresolvedUUIDs(t *testing.T) {
	resolved := map[string]*models.MowojangResponse{
		"resolved": {UUID: "resolved", Name: "Resolved"},
	}

	got := uniqueUnresolvedUUIDs([]string{"", "a", "resolved", "a", "b", "b"}, resolved)
	want := []string{"a", "b"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q: %v", i, got[i], want[i], got)
		}
	}
}

// A build resolves the player and looks up member names at the same time; both must share one Mojang fetch.
func TestResolvePlayerAndGetUsernameShareOneFetch(t *testing.T) {
	const uuid = "0123456789abcdef0123456789abcdef"

	originalClient := HTTPClient
	t.Cleanup(func() { HTTPClient = originalClient })

	var sessionCalls atomic.Int32
	release := make(chan struct{})
	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "sessionserver.mojang.com") {
				sessionCalls.Add(1)
				<-release
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"` + uuid + `","name":"Shared"}`))),
				}, nil
			}
			// The mirror is down, as it was in production.
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(bytes.NewReader(nil))}, nil
		}),
	}

	var wg sync.WaitGroup
	var resolvedName, username string
	wg.Go(func() {
		resolved, err := ResolvePlayerContext(context.Background(), uuid)
		if err == nil {
			resolvedName = resolved.Name
		}
	})
	wg.Go(func() {
		username, _ = GetUsernameContext(context.Background(), uuid)
	})
	// Give both callers time to reach the fetch before Mojang answers.
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()

	if resolvedName != "Shared" || username != "Shared" {
		t.Fatalf("got names %q and %q, want Shared", resolvedName, username)
	}
	if got := sessionCalls.Load(); got != 1 {
		t.Fatalf("sessionserver called %d times, want 1", got)
	}

	// The name is now known to this process: neither call asks Mojang again.
	if _, err := ResolvePlayerContext(context.Background(), uuid); err != nil {
		t.Fatal(err)
	}
	if got := sessionCalls.Load(); got != 1 {
		t.Fatalf("sessionserver called %d times after the name was cached, want 1", got)
	}
}

// A stalled mirror must not hold the lookup: after mowojangTimeout() it falls back to Mojang.
func TestResolvePlayerFallsBackWhenMirrorStalls(t *testing.T) {
	if mowojangURL() == "" {
		t.Skip("SKYCRYPT_MOWOJANG_URL is not set")
	}
	const uuid = "fedcba9876543210fedcba9876543210"

	originalClient, originalTimeout := HTTPClient, mowojangTimeout
	t.Cleanup(func() { HTTPClient, mowojangTimeout = originalClient, originalTimeout })
	mowojangTimeout = func() time.Duration { return 50 * time.Millisecond }

	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "sessionserver.mojang.com") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"` + uuid + `","name":"Fallback"}`))),
				}, nil
			}
			<-req.Context().Done()
			return nil, req.Context().Err()
		}),
	}

	start := time.Now()
	resolved, err := ResolvePlayerContext(context.Background(), uuid)
	if err != nil || resolved.Name != "Fallback" {
		t.Fatalf("got %#v, %v; want the fallback name", resolved, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("lookup took %s with a stalled mirror", elapsed)
	}
}

// A name no player has is remembered: asking again must not cost another Mojang call.
func TestMissingPlayerIsCached(t *testing.T) {
	const username = "NoSuchPlayer_Cached"

	originalClient := HTTPClient
	t.Cleanup(func() { HTTPClient = originalClient })

	var mojangCalls atomic.Int32
	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Host, "api.mojang.com") {
				mojangCalls.Add(1)
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader([]byte("player not found")))}, nil
		}),
	}

	for range 3 {
		if _, err := GetUUIDContext(context.Background(), username); !errors.Is(err, ErrPlayerNotFound) {
			t.Fatalf("err = %v, want ErrPlayerNotFound", err)
		}
	}
	if uuid, err := GetUUIDContext(context.Background(), strings.ToUpper(username), false); uuid != "" || err != nil {
		t.Fatalf("got %q, %v; want an empty answer without an error", uuid, err)
	}
	if got := mojangCalls.Load(); got != 1 {
		t.Fatalf("Mojang called %d times, want 1", got)
	}
}

// KnownPlayersContext must answer without waiting for Mojang, have the names on the next call, and stop asking for a
// player Mojang can't name.
func TestKnownPlayersDoesNotWaitForMojang(t *testing.T) {
	const named, nameless = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa01", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa02"

	originalClient := HTTPClient
	t.Cleanup(func() { HTTPClient = originalClient })

	release := make(chan struct{})
	var calls atomic.Int32
	HTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-release
			if strings.HasSuffix(req.URL.Path, named) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"` + named + `","name":"Named"}`))}, nil
			}
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}

	known, pending := KnownPlayersContext(t.Context(), []string{named, nameless})
	if len(known) != 0 || len(pending) != 2 {
		t.Fatalf("got known=%v pending=%v, want both pending", known, pending)
	}
	close(release)

	deadline := time.Now().Add(5 * time.Second)
	for {
		known, pending = KnownPlayersContext(t.Context(), []string{named, nameless})
		if len(pending) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(pending) != 0 || known[named] == nil || known[named].Name != "Named" || known[nameless] != nil {
		t.Fatalf("got known=%v pending=%v, want only Named", known, pending)
	}

	before := calls.Load()
	KnownPlayersContext(t.Context(), []string{named, nameless})
	time.Sleep(50 * time.Millisecond)
	if after := calls.Load(); after != before {
		t.Fatalf("asked Mojang %d more times about players already looked up", after-before)
	}
}

// Fiber reuses the buffer a path parameter points into once the request is over.
func TestSharedPlayerKeepsItsUUID(t *testing.T) {
	const uuid = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	usernameLocalCache.Set("username:"+uuid, "Alice", time.Minute)
	buffer := []byte(uuid)
	player, err := resolvePlayerByUUIDShared(t.Context(), unsafe.String(&buffer[0], len(buffer)))
	if err != nil {
		t.Fatal(err)
	}
	copy(buffer, "bbbb")
	if player.UUID != uuid {
		t.Fatalf("the player's UUID became %s", player.UUID)
	}
}
