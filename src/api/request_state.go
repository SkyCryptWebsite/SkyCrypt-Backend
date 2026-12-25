package api

import (
	"context"
	"errors"
	"skycrypt/src/forensics"
	"skycrypt/src/utility"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// ErrNotCached is returned to callers that may only read cached data when nothing is cached for the request.
var ErrNotCached = errors.New("data isn't cached and the caller may not fetch it from Hypixel")

// RequestState carries per-request caching rules from the auth middleware down to the upstream fetchers.
type RequestState struct {
	// CacheOnly stops requests to Hypixel: Hypixel's policy forbids proxying it for third parties.
	CacheOnly bool
	// StoredMaxAge serves the last stored copy when it is younger than this, and only asks Hypixel without one. 0
	// always asks. Set for crawlers and link previews Cloudflare verified (X-Known-Bot), which made most cold builds,
	// and for the embeds and stats the frontend puts in a profile page's HTML: neither needs current data, and the stored
	// copy costs no Hypixel request.
	StoredMaxAge time.Duration
	// DeferNames answers without the names of coop members nobody has looked up yet, instead of waiting for Mojang.
	// Set for our frontend (X-Defer-Names), which looks them up when it shows them; API key callers always get
	// complete names.
	DeferNames bool
	stale      atomic.Bool
	notCached  atomic.Bool
	// staleFetchedAt is when the oldest stored data the request fell back to was fetched (Unix ms), 0 for none.
	staleFetchedAt atomic.Int64
}

// markStaleFetchedAt records stored data fetched at fetchedAt, keeping the oldest.
func (s *RequestState) markStaleFetchedAt(fetchedAt int64) {
	if fetchedAt <= 0 {
		return
	}
	for {
		current := s.staleFetchedAt.Load()
		if current != 0 && current <= fetchedAt {
			return
		}
		if s.staleFetchedAt.CompareAndSwap(current, fetchedAt) {
			return
		}
	}
}

type requestStateKey struct{}

func WithRequestState(ctx context.Context, state *RequestState) context.Context {
	return context.WithValue(ctx, requestStateKey{}, state)
}

func requestState(ctx context.Context) *RequestState {
	state, _ := ctx.Value(requestStateKey{}).(*RequestState)
	return state
}

// ServedStale reports whether the request used fallback data, which must not be cached as fresh.
func ServedStale(ctx context.Context) bool {
	state := requestState(ctx)
	return state != nil && state.stale.Load()
}

// StaleFetchedAt is when the oldest stored data the request was built from was fetched from Hypixel, because Hypixel
// couldn't be reached. It is zero when every part was fresh.
func StaleFetchedAt(ctx context.Context) time.Time {
	state := requestState(ctx)
	if state == nil || state.staleFetchedAt.Load() == 0 {
		return time.Time{}
	}
	return time.UnixMilli(state.staleFetchedAt.Load())
}

// SkipCaching keeps a response that was built with a part missing out of the caches, like stale fallback data.
func SkipCaching(ctx context.Context) {
	if state := requestState(ctx); state != nil {
		state.stale.Store(true)
	}
}

// MissedCache reports whether a cache-only request needed data that wasn't cached.
func MissedCache(ctx context.Context) bool {
	state := requestState(ctx)
	return state != nil && state.notCached.Load()
}

func isCacheOnly(ctx context.Context) bool {
	state := requestState(ctx)
	return state != nil && state.CacheOnly
}

type flightResult[T any] struct {
	value          T
	stale          bool
	notCached      bool
	staleFetchedAt int64
}

// Share runs fn once per key across concurrent callers in group. The shared call gets its own RequestState and a
// context no single caller can cancel, bounded by timeout; its stale and notCached flags (and the stale data's age) are copied onto every
// caller's state, not just the caller that happened to start it.
func Share[T any](ctx context.Context, group *singleflight.Group, key string, timeout time.Duration, fn func(ctx context.Context) (T, error)) (T, error) {
	start := time.Now()
	led := false
	result, err, _ := group.Do(flightKey(ctx, key), func() (interface{}, error) {
		led = true
		flightState := &RequestState{CacheOnly: isCacheOnly(ctx), StoredMaxAge: StoredMaxAge(ctx), DeferNames: DefersNames(ctx)}
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(WithRequestState(ctx, flightState)), timeout)
		defer cancel()

		value, err := fn(flightCtx)
		return flightResult[T]{
			value: value, stale: flightState.stale.Load(), notCached: flightState.notCached.Load(),
			staleFetchedAt: flightState.staleFetchedAt.Load(),
		}, err
	})

	if !led && utility.IsForensicsEnabled() {
		// Joined a call another request started: the time is spent waiting on that request's work.
		forensics.RecordSharedWait(ctx, time.Since(start))
	}

	flight, _ := result.(flightResult[T])
	if state := requestState(ctx); state != nil {
		if flight.stale {
			state.stale.Store(true)
		}
		if flight.notCached {
			state.notCached.Store(true)
		}
		state.markStaleFetchedAt(flight.staleFetchedAt)
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return flight.value, nil
}

// sharedFetch runs an upstream fetch once per key across concurrent callers.
func sharedFetch[T any](ctx context.Context, key string, fetch func(fetchCtx context.Context) (T, error)) (T, error) {
	return Share(ctx, &hypixelFetchGroup, key, hypixelRequestTimeout, fetch)
}

// DefersNames reports whether the caller takes a response with names missing; see RequestState.DeferNames.
func DefersNames(ctx context.Context) bool {
	state := requestState(ctx)
	return state != nil && state.DeferNames
}

// StoredMaxAge is how old stored data the caller accepts, 0 for none; see RequestState.StoredMaxAge.
func StoredMaxAge(ctx context.Context) time.Duration {
	if state := requestState(ctx); state != nil {
		return state.StoredMaxAge
	}
	return 0
}

// flightKey keeps cache-only, stored-first and fetching callers out of each other's singleflight calls, so a page
// never gets the old data a bot's or an embed's call was built from.
func flightKey(ctx context.Context, key string) string {
	if isCacheOnly(ctx) {
		return key + ":cache-only"
	}
	if maxAge := StoredMaxAge(ctx); maxAge > 0 {
		return key + ":stored:" + maxAge.String()
	}
	return key
}
