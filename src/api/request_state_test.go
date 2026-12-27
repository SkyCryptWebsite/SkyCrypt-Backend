package api

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWithFallbackCacheOnlyNeverFetches(t *testing.T) {
	ctx := WithRequestState(context.Background(), &RequestState{CacheOnly: true})

	_, fresh, err := withFallback(ctx, func() ([]byte, error) {
		t.Fatal("cache-only requests must not reach Hypixel")
		return nil, nil
	}, func(context.Context) ([]byte, time.Time, bool) { return nil, time.Time{}, false })
	if !errors.Is(err, ErrNotCached) || fresh {
		t.Fatalf("got fresh=%v err=%v, want ErrNotCached", fresh, err)
	}
	if !MissedCache(ctx) {
		t.Fatal("the miss must be recorded so the middleware can answer NOT_CACHED")
	}
}

// A hanging upstream uses up the request's deadline. The stored copy must still be readable then.
func TestWithFallbackReadsStoreAfterDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(WithRequestState(context.Background(), &RequestState{}), time.Millisecond)
	defer cancel()

	body, fresh, err := withFallback(ctx, func() ([]byte, error) {
		<-ctx.Done()
		return nil, upstreamError("Hypixel", ctx.Err())
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		return []byte(`{}`), time.Now(), ctx.Err() == nil
	})
	if err != nil || fresh || string(body) != `{}` {
		t.Fatalf("got body=%q fresh=%v err=%v, want the stored copy", body, fresh, err)
	}
}

func TestWithFallbackFetchesForFullAccess(t *testing.T) {
	ctx := WithRequestState(context.Background(), &RequestState{})

	body, fresh, err := withFallback(ctx, func() ([]byte, error) { return []byte(`{}`), nil },
		func(context.Context) ([]byte, time.Time, bool) {
			t.Fatal("a successful fetch must not read the store")
			return nil, time.Time{}, false
		})
	if err != nil || !fresh || string(body) != `{}` {
		t.Fatalf("got body=%q fresh=%v err=%v", body, fresh, err)
	}
	if ServedStale(ctx) || MissedCache(ctx) {
		t.Fatal("a fresh fetch is neither stale nor a cache miss")
	}
	if flightKey(ctx, "profiles:x") == flightKey(WithRequestState(ctx, &RequestState{CacheOnly: true}), "profiles:x") {
		t.Fatal("cache-only and fetching callers must not share a singleflight call")
	}
}

func TestSharedFetchCopiesFlagsToEveryCaller(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var fetches atomic.Int32
	fetch := func(fetchCtx context.Context) (string, error) {
		fetches.Add(1)
		close(started)
		<-release
		requestState(fetchCtx).stale.Store(true)
		return "body", nil
	}

	leader := WithRequestState(context.Background(), &RequestState{})
	follower := WithRequestState(context.Background(), &RequestState{})

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := sharedFetch(leader, "test:shared", fetch); err != nil {
			t.Error(err)
		}
	}()
	<-started

	followerDone := make(chan string)
	go func() {
		body, _ := sharedFetch(follower, "test:shared", fetch)
		followerDone <- body
	}()
	time.Sleep(50 * time.Millisecond) // let the follower join the in-flight call
	close(release)
	<-done

	if body := <-followerDone; body != "body" {
		t.Fatalf("follower got %q", body)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected one shared fetch, got %d", fetches.Load())
	}
	if !ServedStale(leader) || !ServedStale(follower) {
		t.Fatal("stale data must be flagged for the follower too, or its response gets cached as fresh")
	}
}

func TestStaleFetchedAtKeepsOldest(t *testing.T) {
	state := &RequestState{}
	ctx := WithRequestState(context.Background(), state)
	if !StaleFetchedAt(ctx).IsZero() {
		t.Fatal("a fresh request has no stale time")
	}
	newer := time.Now().Add(-time.Minute)
	older := time.Now().Add(-time.Hour)
	state.markStaleFetchedAt(newer.UnixMilli())
	state.markStaleFetchedAt(older.UnixMilli())
	state.markStaleFetchedAt(newer.UnixMilli())
	if got := StaleFetchedAt(ctx); got.UnixMilli() != older.UnixMilli() {
		t.Fatalf("stale time %v, want the oldest %v", got, older)
	}
}

func TestHypixelCooldownFromHeaders(t *testing.T) {
	defer hypixelCooldownUntil.Store(0)
	for _, c := range []struct {
		header http.Header
		want   time.Duration
	}{
		{http.Header{"Retry-After": {"12"}}, 12 * time.Second},
		{http.Header{"Ratelimit-Reset": {"40"}}, 40 * time.Second},
		{http.Header{}, 30 * time.Second},
		{http.Header{"Retry-After": {"9999"}}, 5 * time.Minute},
	} {
		if got := startHypixelCooldown(context.Background(), c.header); got != c.want {
			t.Errorf("cooldown for %v = %v, want %v", c.header, got, c.want)
		}
	}
	if wait := hypixelCooldown(context.Background()); wait <= 0 {
		t.Fatal("a recorded cooldown should still be running")
	}
	if _, err := getHypixelBody(context.Background(), "https://api.hypixel.net/v2/skyblock/profiles", nil); err == nil || !errors.Is(err, ErrUpstream) {
		t.Fatalf("a request during the cooldown should fail at once as ErrUpstream, got %v", err)
	}
}

func TestWithFallbackStoredFirst(t *testing.T) {
	stored := func(age time.Duration, ok bool) func(context.Context) ([]byte, time.Time, bool) {
		return func(context.Context) ([]byte, time.Time, bool) {
			return []byte(`"stored"`), time.Now().Add(-age), ok
		}
	}
	fetch := func(called *bool) func() ([]byte, error) {
		return func() ([]byte, error) { *called = true; return []byte(`"fresh"`), nil }
	}

	t.Run("recent stored copy skips Hypixel", func(t *testing.T) {
		ctx := WithRequestState(context.Background(), &RequestState{StoredMaxAge: 24 * time.Hour})
		fetched := false
		body, fresh, err := withFallback(ctx, fetch(&fetched), stored(time.Hour, true))
		if err != nil || fresh || fetched || string(body) != `"stored"` {
			t.Fatalf("got body=%q fresh=%v fetched=%v err=%v", body, fresh, fetched, err)
		}
		if !ServedStale(ctx) || StaleFetchedAt(ctx).IsZero() {
			t.Fatal("stored data must be marked stale so the response isn't cached as fresh")
		}
	})

	for name, load := range map[string]func(context.Context) ([]byte, time.Time, bool){
		"old stored copy": stored(25*time.Hour, true),
		"no stored copy":  stored(0, false),
	} {
		t.Run(name+" asks Hypixel", func(t *testing.T) {
			ctx := WithRequestState(context.Background(), &RequestState{StoredMaxAge: 24 * time.Hour})
			fetched := false
			body, fresh, err := withFallback(ctx, fetch(&fetched), load)
			if err != nil || !fresh || !fetched || string(body) != `"fresh"` || ServedStale(ctx) {
				t.Fatalf("got body=%q fresh=%v fetched=%v err=%v", body, fresh, fetched, err)
			}
		})
	}

	people := WithRequestState(context.Background(), &RequestState{})
	bots := WithRequestState(context.Background(), &RequestState{StoredMaxAge: 24 * time.Hour})
	if flightKey(people, "profiles:x") == flightKey(bots, "profiles:x") {
		t.Fatal("a person must never join a bot's stored-first call")
	}
	embeds := WithRequestState(context.Background(), &RequestState{StoredMaxAge: 72 * time.Hour})
	if flightKey(embeds, "profiles:x") == flightKey(bots, "profiles:x") {
		t.Fatal("callers accepting different ages must not share a call")
	}
}

// Without the ping settings every request on a connection that died silently waits out its whole timeout, and so does
// each one after it, because they all share that connection.
func TestDeadHTTP2ConnectionIsReplaced(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()

	// The relay goes silent for its first connection only, without closing it.
	relay, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relay.Close() }()
	var silent atomic.Bool
	go func() {
		for first := true; ; first = false {
			client, err := relay.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				return
			}
			dies := first
			forward := func(to, from net.Conn) {
				buffer := make([]byte, 32<<10)
				for {
					n, err := from.Read(buffer)
					if err != nil {
						_ = to.Close()
						return
					}
					if !dies || !silent.Load() {
						_, _ = to.Write(buffer[:n])
					}
				}
			}
			go forward(upstream, client)
			go forward(client, upstream)
		}
	}()

	if baseTransport.HTTP2 == nil || baseTransport.HTTP2.SendPingTimeout <= 0 || baseTransport.HTTP2.PingTimeout <= 0 {
		t.Fatal("the Hypixel transport doesn't check for dead connections")
	}
	transport := baseTransport.Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the test server's certificate
	transport.HTTP2.SendPingTimeout, transport.HTTP2.PingTimeout = 100*time.Millisecond, 100*time.Millisecond
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	get := func() error {
		resp, err := client.Get("https://" + relay.Addr().String())
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}

	if err := get(); err != nil {
		t.Fatal(err)
	}
	silent.Store(true)
	start := time.Now()
	if err := get(); err == nil {
		t.Fatal("the request on the dead connection should fail")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("the dead connection was only noticed after %s", elapsed)
	}
	if err := get(); err != nil {
		t.Fatalf("the next request should use a new connection: %v", err)
	}
}
