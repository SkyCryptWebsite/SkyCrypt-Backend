package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	redis "skycrypt/src/db"
	"skycrypt/src/forensics"
	"skycrypt/src/hypixelsync"
	"skycrypt/src/localcache"
	"skycrypt/src/models"
	"skycrypt/src/security"
	"skycrypt/src/store"
	"skycrypt/src/utility"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	"github.com/gofiber/fiber/v3"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

var hypixelFetchGroup singleflight.Group

var hypixelRequestTimeout = 30 * time.Second

// The endpoints one page load calls at once (stats, networth, inventory, combined, embed) each need the same
// profiles and museum. Parsing a profiles body is most of a build's CPU, so a parsed value is kept for a moment and
// concurrent readers share one parse. The cache is tiny and short-lived so it holds no memory between page loads.
// Values are shared between requests and must be treated as read-only.
const parsedCacheTTL = 2 * time.Second

var (
	parsedProfiles = newParsedCache[*models.HypixelProfilesResponse](parsedCacheEntries())
	parsedMuseums  = newParsedCache[map[string]*skycrypttypes.Museum](parsedCacheEntries())
	parseGroup     singleflight.Group
)

// parsedCacheEntries is 4 for a prefork child, which serves one page load at a time. A process serving alone gets
// every page load, so it keeps room for a few per core; entries expire after parsedCacheTTL either way.
func parsedCacheEntries() int {
	if fiber.IsChild() {
		return 4
	}
	return max(4, 4*runtime.GOMAXPROCS(0))
}

func newParsedCache[T any](maxEntries int) *localcache.LocalCache[T] {
	cache := localcache.NewLocalCache[T](maxEntries)
	cache.SweepExpiredEvery(parsedCacheTTL)
	return cache
}

// readParsed reads and parses the body cached in Redis under key, through local when it is set.
func readParsed[T any](ctx context.Context, local *localcache.LocalCache[T], key string, parse func([]byte) (T, error)) (T, bool) {
	var zero T
	if local == nil {
		value, err := readAndParse(ctx, key, parse)
		return value, err == nil
	}
	if value, ok, _ := local.Get(key); ok {
		return value, true
	}
	result, err, _ := parseGroup.Do(key, func() (any, error) {
		value, err := readAndParse(context.WithoutCancel(ctx), key, parse)
		if err == nil {
			local.Set(key, value, parsedCacheTTL, 0)
		}
		return value, err
	})
	if err != nil {
		return zero, false
	}
	return result.(T), true
}

var errNotInRedis = errors.New("not cached in Redis")

func readAndParse[T any](ctx context.Context, key string, parse func([]byte) (T, error)) (T, error) {
	var zero T
	body, err := redis.GetBytesContext(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(body) == 0 {
		return zero, errNotInRedis
	}
	return parse(body)
}

const (
	playerCacheTTL         = 24 * time.Hour
	profilesCacheTTL       = 5 * time.Minute
	museumCacheTTL         = 30 * time.Minute
	gardenCacheTTL         = 30 * time.Minute
	hypixelRequestAttempts = 2
)

func GetPlayer(uuid string) (*skycrypttypes.Player, error) {
	return GetPlayerContext(context.Background(), uuid)
}

func GetPlayerContext(ctx context.Context, uuid string) (*skycrypttypes.Player, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("api.GetPlayer")()
	}

	var response skycrypttypes.Player

	if !utility.IsUUID(uuid) {
		respUUID, err := GetUUIDContext(ctx, uuid)
		if err != nil {
			return &response, err
		}

		uuid = respUUID
	}

	if player, ok := getPlayerFromCache(ctx, uuid); ok {
		return player, nil
	}

	result, err := sharedFetch(ctx, fmt.Sprintf("player:%s", uuid), func(fetchCtx context.Context) (*skycrypttypes.Player, error) {
		if player, ok := getPlayerFromCache(fetchCtx, uuid); ok {
			return player, nil
		}

		return fetchPlayerFresh(fetchCtx, uuid)
	})
	if err != nil {
		return &response, err
	}

	return result, nil
}

func getPlayerFromCache(ctx context.Context, uuid string) (*skycrypttypes.Player, bool) {
	return readParsed(ctx, nil, fmt.Sprintf(`player:%s`, uuid), parsePlayer)
}

func parsePlayer(body []byte) (*skycrypttypes.Player, error) {
	var rawReponse models.HypixelPlayerResponse
	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}
	return &rawReponse.Player, nil
}

func fetchPlayerFresh(ctx context.Context, uuid string) (*skycrypttypes.Player, error) {
	var rawReponse models.HypixelPlayerResponse
	var response skycrypttypes.Player

	key := fmt.Sprintf(`player:%s`, uuid)
	body, fresh, err := withFallback(ctx, key, func() ([]byte, error) {
		return getHypixelBody(ctx, "https://api.hypixel.net/v2/player", url.Values{"uuid": {uuid}})
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		return store.LoadPlayer(ctx, uuid)
	})
	if err != nil {
		return &response, err
	}

	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return &rawReponse.Player, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}

	if fresh {
		cacheFresh(ctx, key, body, playerCacheTTL)
	}
	if utility.IsForensicsEnabled() {
		forensics.Logger.Info("api_response_parsed",
			zap.String("api", "GetPlayer"),
			zap.String("uuid", uuid),
			zap.Int("response_size_bytes", len(body)),
		)
	}

	return &rawReponse.Player, nil
}

func GetProfiles(uuid string) (*models.HypixelProfilesResponse, error) {
	return GetProfilesContext(context.Background(), uuid)
}

func GetProfilesContext(ctx context.Context, uuid string) (*models.HypixelProfilesResponse, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("api.GetProfiles")()
	}

	var response models.HypixelProfilesResponse
	if !utility.IsUUID(uuid) {
		respUUID, err := GetUUIDContext(ctx, uuid)
		if err != nil {
			return &response, err
		}

		uuid = respUUID
	}

	if profiles, ok := getProfilesFromCache(ctx, uuid); ok {
		return profiles, nil
	}

	result, err := sharedFetch(ctx, fmt.Sprintf("profiles:%s", uuid), func(fetchCtx context.Context) (*models.HypixelProfilesResponse, error) {
		if profiles, ok := getProfilesFromCache(fetchCtx, uuid); ok {
			return profiles, nil
		}

		return fetchProfilesFresh(fetchCtx, uuid)
	})
	if err != nil {
		return &response, err
	}

	return result, nil
}

func getProfilesFromCache(ctx context.Context, uuid string) (*models.HypixelProfilesResponse, bool) {
	return readParsed(ctx, parsedProfiles, fmt.Sprintf(`profiles:%s`, uuid), parseProfiles)
}

func parseProfiles(body []byte) (*models.HypixelProfilesResponse, error) {
	var response models.HypixelProfilesResponse
	if err := hypixelJSON.Unmarshal(body, &response); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}
	return &response, nil
}

func fetchProfilesFresh(ctx context.Context, uuid string) (*models.HypixelProfilesResponse, error) {
	var response models.HypixelProfilesResponse

	key := fmt.Sprintf(`profiles:%s`, uuid)
	body, fresh, err := withFallback(ctx, key, func() ([]byte, error) {
		return getHypixelBody(ctx, "https://api.hypixel.net/v2/skyblock/profiles", url.Values{"uuid": {uuid}})
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		return store.LoadProfiles(ctx, uuid)
	})
	if err != nil {
		return &response, err
	}

	if err := hypixelJSON.Unmarshal(body, &response); err != nil {
		return &response, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}

	if response.Cause != "" && !response.Success {
		return &response, fmt.Errorf("%w: Hypixel couldn't return profiles: %s", ErrUpstream, response.Cause)
	}

	if fresh {
		parsedProfiles.Set(key, &response, parsedCacheTTL, 0)
		cacheFreshParsed(ctx, key, body, profilesCacheTTL)
	}
	if utility.IsForensicsEnabled() {
		forensics.Logger.Info("api_response_parsed",
			zap.String("api", "GetProfiles"),
			zap.String("uuid", uuid),
			zap.Int("response_size_bytes", len(body)),
		)
	}

	return &response, nil
}

func GetProfile(uuid string, profileId ...string) (*skycrypttypes.Profile, error) {
	return GetProfileContext(context.Background(), uuid, profileId...)
}

func GetProfileContext(ctx context.Context, uuid string, profileId ...string) (*skycrypttypes.Profile, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("api.GetProfile")()
	}

	profiles, err := GetProfilesContext(ctx, uuid)
	if err != nil {
		return &skycrypttypes.Profile{}, err
	}

	// If no profileId provided, return the first profile or selected profile
	if len(profileId) == 0 || (len(profileId) == 1 && profileId[0] == "") {
		if len(profiles.Profiles) == 0 {
			return &skycrypttypes.Profile{}, fmt.Errorf("%w: no profiles found for UUID %s", ErrProfileNotFound, uuid)
		}

		for _, profile := range profiles.Profiles {
			if profile.Selected {
				return &profile, nil
			}
		}

		// A copy, like the selected profile above: profiles is the parsed cache shared between requests, and callers
		// fill in fields such as Banking.
		first := profiles.Profiles[0]
		return &first, nil
	}

	// If profileId is provided, search for it
	targetProfileId := profileId[0]
	for _, profile := range profiles.Profiles {
		if strings.EqualFold(profile.ProfileID, targetProfileId) || strings.EqualFold(profile.CuteName, targetProfileId) {
			return &profile, nil
		}
	}

	return &skycrypttypes.Profile{}, fmt.Errorf("%w: profile with ID %s not found for UUID %s", ErrProfileNotFound, targetProfileId, uuid)
}

func GetMuseum(profileId string) (map[string]*skycrypttypes.Museum, error) {
	return GetMuseumContext(context.Background(), profileId)
}

func GetMuseumContext(ctx context.Context, profileId string) (map[string]*skycrypttypes.Museum, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("api.GetMuseum")()
	}

	if museum, ok := getMuseumFromCache(ctx, profileId); ok {
		return museum, nil
	}

	result, err := sharedFetch(ctx, fmt.Sprintf("museum:%s", profileId), func(fetchCtx context.Context) (map[string]*skycrypttypes.Museum, error) {
		if museum, ok := getMuseumFromCache(fetchCtx, profileId); ok {
			return museum, nil
		}

		return fetchMuseumFresh(fetchCtx, profileId)
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

func getMuseumFromCache(ctx context.Context, profileId string) (map[string]*skycrypttypes.Museum, bool) {
	return readParsed(ctx, parsedMuseums, fmt.Sprintf(`museum:%s`, profileId), parseMuseum)
}

func parseMuseum(body []byte) (map[string]*skycrypttypes.Museum, error) {
	var rawReponse models.HypixelMuseumResponse
	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}
	return rawReponse.Members, nil
}

func fetchMuseumFresh(ctx context.Context, profileId string) (map[string]*skycrypttypes.Museum, error) {
	var rawReponse models.HypixelMuseumResponse

	key := fmt.Sprintf(`museum:%s`, profileId)
	body, fresh, err := withFallback(ctx, key, func() ([]byte, error) {
		return getHypixelBody(ctx, "https://api.hypixel.net/v2/skyblock/museum", url.Values{"profile": {profileId}})
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		return store.LoadMuseum(ctx, profileId)
	})
	if err != nil {
		return nil, err
	}

	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}

	if fresh {
		parsedMuseums.Set(key, rawReponse.Members, parsedCacheTTL, 0)
		cacheFreshParsed(ctx, key, body, museumCacheTTL)
	}
	return rawReponse.Members, nil
}

func GetGarden(profileId string) (*skycrypttypes.Garden, error) {
	return GetGardenContext(context.Background(), profileId)
}

func GetGardenContext(ctx context.Context, profileId string) (*skycrypttypes.Garden, error) {
	if utility.IsForensicsEnabled() {
		defer forensics.TrackSpan("api.GetGarden")()
	}

	if garden, ok := getGardenFromCache(ctx, profileId); ok {
		return garden, nil
	}

	result, err := sharedFetch(ctx, fmt.Sprintf("garden:%s", profileId), func(fetchCtx context.Context) (*skycrypttypes.Garden, error) {
		if garden, ok := getGardenFromCache(fetchCtx, profileId); ok {
			return garden, nil
		}

		return fetchGardenFresh(fetchCtx, profileId)
	})
	if err != nil {
		return nil, err
	}

	return result, nil
}

func getGardenFromCache(ctx context.Context, profileId string) (*skycrypttypes.Garden, bool) {
	return readParsed(ctx, nil, fmt.Sprintf(`garden:%s`, profileId), parseGarden)
}

func parseGarden(body []byte) (*skycrypttypes.Garden, error) {
	var rawReponse models.HypixelGardenResponse
	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}
	return &rawReponse.Garden, nil
}

func fetchGardenFresh(ctx context.Context, profileId string) (*skycrypttypes.Garden, error) {
	var rawReponse models.HypixelGardenResponse

	key := fmt.Sprintf(`garden:%s`, profileId)
	body, fresh, err := withFallback(ctx, key, func() ([]byte, error) {
		return getHypixelBody(ctx, "https://api.hypixel.net/v2/skyblock/garden", url.Values{"profile": {profileId}})
	}, func(ctx context.Context) ([]byte, time.Time, bool) {
		return store.LoadGarden(ctx, profileId)
	})
	if errors.Is(err, errHypixelNotFound) {
		store.EnqueueNoGarden(ctx, profileId)
		return nil, fmt.Errorf("%w: profile %s has no garden", ErrGardenNotFound, profileId)
	}
	if err != nil {
		return nil, err
	}
	// The store keeps an empty body for a profile Hypixel had no garden for.
	if len(body) == 0 {
		return nil, fmt.Errorf("%w: profile %s has no garden", ErrGardenNotFound, profileId)
	}

	if err := hypixelJSON.Unmarshal(body, &rawReponse); err != nil {
		return nil, fmt.Errorf("%w: error parsing Hypixel JSON: %v", ErrUpstream, err)
	}

	if fresh {
		cacheFresh(ctx, key, body, gardenCacheTTL)
	}
	return &rawReponse.Garden, nil
}

// withFallback fetches from upstream and, when that fails, serves the last stored copy from load. Cache-only requests
// never reach the upstream and only get the stored copy. fresh is false for stored bodies, which callers must not
// cache as current data. A definite "not found" from upstream is passed on, never answered with old data.
func withFallback(ctx context.Context, key string, fetch func() ([]byte, error), load func(context.Context) ([]byte, time.Time, bool)) (body []byte, fresh bool, err error) {
	state := requestState(ctx)
	if state != nil && state.PreferStored && !state.CacheOnly {
		if stored, fetchedAt, ok := load(ctx); ok && time.Since(fetchedAt) < preferStoredMaxAge {
			state.stale.Store(true)
			state.markStaleFetchedAt(fetchedAt.UnixMilli())
			return stored, false, nil
		}
	}
	if state == nil || !state.CacheOnly {
		body, err = fetch()
		if err == nil {
			return body, true, nil
		}
		if errors.Is(err, errHypixelNotFound) {
			return nil, false, err
		}
	}

	stale, fetchedAt, ok := load(ctx)
	if !ok {
		if on, _ := store.Status(); !on {
			if state != nil && state.CacheOnly {
				store.LogUnavailable("a cache-only request")
			} else {
				store.LogUnavailable("serving stored data after an upstream failure")
			}
		}
		if state != nil && state.CacheOnly {
			state.notCached.Store(true)
			return nil, false, ErrNotCached
		}
		return nil, false, err
	}
	if state != nil {
		state.stale.Store(true)
		state.markStaleFetchedAt(fetchedAt.UnixMilli())
	}
	if err != nil && utility.IsForensicsEnabled() {
		forensics.Logger.Warn("upstream_fallback_served",
			zap.String("key", key),
			zap.Error(security.RedactError(err)),
		)
	}
	return stale, false, nil
}

// preferStoredMaxAge is how old stored data a PreferStored request accepts before asking Hypixel.
const preferStoredMaxAge = 24 * time.Hour

// cacheFresh caches a good upstream body in Redis and queues it for the long-term store and for data sync partners,
// which both read it back from Redis, so a body that didn't make it into Redis isn't queued.
func cacheFresh(ctx context.Context, key string, body []byte, ttl time.Duration) {
	if err := redis.SetContext(ctx, key, body, int(ttl.Seconds())); err == nil {
		store.Enqueue(ctx, key)
		hypixelsync.Offer(ctx, key)
	}
}

// cacheFreshParsed is cacheFresh for a body whose parsed form is already in this process's memory. Compressing and
// sending a profiles body takes about 6 ms, and in a process serving alone nobody needs the Redis copy until the
// parsed one expires, so the request doesn't wait for it. Other prefork children do need it at once.
func cacheFreshParsed(ctx context.Context, key string, body []byte, ttl time.Duration) {
	if fiber.IsChild() {
		cacheFresh(ctx, key, body, ttl)
		return
	}
	// The request may be over before this is.
	go cacheFresh(context.WithoutCancel(ctx), key, body, ttl)
}

// getHypixelBody retries once on a transport error. The transport drops a connection that failed, so the retry
// gets a working one without closing the idle connections every other upstream call shares.
// After a 429 the API key is out of requests until Hypixel's window resets, and every request sent before then only
// keeps it limited. Each process remembers the reset, and Redis shares it with the other prefork processes; until
// then requests fail at once, so callers serve stored data instead.
const hypixelCooldownKey = "hypixel:cooldown"

var hypixelCooldownUntil atomic.Int64 // Unix ms

// hypixelCooldown returns how long Hypixel asked to wait, or 0.
func hypixelCooldown(ctx context.Context) time.Duration {
	now := time.Now().UnixMilli()
	if until := hypixelCooldownUntil.Load(); until > now {
		return time.Duration(until-now) * time.Millisecond
	}
	value, err := redis.GetContext(ctx, hypixelCooldownKey)
	if err != nil || value == "" {
		return 0
	}
	until, err := strconv.ParseInt(value, 10, 64)
	if err != nil || until <= now {
		return 0
	}
	hypixelCooldownUntil.Store(until)
	return time.Duration(until-now) * time.Millisecond
}

// startHypixelCooldown records a 429 using Hypixel's Retry-After or RateLimit-Reset header (seconds).
func startHypixelCooldown(ctx context.Context, header http.Header) time.Duration {
	wait := 30 * time.Second
	for _, name := range []string{"Retry-After", "RateLimit-Reset"} {
		if seconds, err := strconv.Atoi(strings.TrimSpace(header.Get(name))); err == nil && seconds > 0 {
			wait = time.Duration(seconds) * time.Second
			break
		}
	}
	wait = min(max(wait, time.Second), 5*time.Minute)
	until := time.Now().Add(wait).UnixMilli()
	hypixelCooldownUntil.Store(until)
	_ = redis.SetContext(ctx, hypixelCooldownKey, strconv.FormatInt(until, 10), int(wait/time.Second)+1)
	fmt.Printf("[HYPIXEL] rate limited; pausing requests for %s\n", wait)
	return wait
}

func hypixelRateLimited(wait time.Duration) error {
	return fmt.Errorf("%w: Hypixel is rate limiting this server; try again in %s", ErrUpstream, wait.Round(time.Second))
}

func getHypixelBody(ctx context.Context, endpoint string, query url.Values) ([]byte, error) {
	if wait := hypixelCooldown(ctx); wait > 0 {
		return nil, hypixelRateLimited(wait)
	}
	for attempt := 0; attempt < hypixelRequestAttempts; attempt++ {
		req, err := buildHypixelRequest(ctx, endpoint, query)
		if err != nil {
			return nil, err
		}

		resp, err := HTTPClient.Do(req)
		if err != nil {
			if shouldRetryHypixelRequest(ctx, err, attempt) {
				continue
			}
			return nil, upstreamError("Hypixel", err)
		}

		body, readErr := func() ([]byte, error) {
			defer func() {
				_ = resp.Body.Close()
			}()

			if resp.StatusCode == http.StatusNotFound {
				return nil, fmt.Errorf("%w: %w", ErrUpstream, errHypixelNotFound)
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				return nil, hypixelRateLimited(startHypixelCooldown(ctx, resp.Header))
			}
			if resp.StatusCode != http.StatusOK {
				return nil, fmt.Errorf("%w: Hypixel returned status code %d", ErrUpstream, resp.StatusCode)
			}

			return io.ReadAll(resp.Body)
		}()
		if readErr != nil {
			if resp.StatusCode == http.StatusOK && shouldRetryHypixelRequest(ctx, readErr, attempt) {
				continue
			}
			if resp.StatusCode == http.StatusOK {
				return nil, upstreamError("Hypixel", readErr)
			}
			return nil, readErr
		}

		if len(body) == 0 {
			return nil, fmt.Errorf("%w: Hypixel sent an empty response", ErrUpstream)
		}

		return body, nil
	}

	return nil, fmt.Errorf("%w: Hypixel failed after %d request attempts", ErrUpstream, hypixelRequestAttempts)
}

func shouldRetryHypixelRequest(ctx context.Context, err error, attempt int) bool {
	if attempt+1 >= hypixelRequestAttempts {
		return false
	}

	return ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

func buildHypixelRequest(ctx context.Context, endpoint string, query url.Values) (*http.Request, error) {
	key := strings.TrimSpace(os.Getenv("HYPIXEL_API_KEY"))
	if key == "" {
		return nil, errors.New("HYPIXEL_API_KEY is not configured")
	}

	requestURL, err := url.Parse(endpoint)
	if err != nil {
		return nil, security.RedactError(fmt.Errorf("invalid Hypixel endpoint: %w", err))
	}

	encodedQuery := requestURL.Query()
	for name := range encodedQuery {
		if isSensitiveQueryName(name) {
			return nil, errors.New("hypixel request URL contains a sensitive query parameter")
		}
	}
	for name, values := range query {
		if isSensitiveQueryName(name) {
			return nil, errors.New("hypixel request query contains a sensitive parameter")
		}
		for _, value := range values {
			encodedQuery.Add(name, value)
		}
	}
	requestURL.RawQuery = encodedQuery.Encode()
	encodedURL := requestURL.String()
	if strings.Contains(encodedURL, key) {
		return nil, errors.New("hypixel request URL contains the configured API key")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, encodedURL, nil)
	if err != nil {
		return nil, security.RedactError(err)
	}
	req.Header.Set("API-Key", key)
	return req, nil
}

func isSensitiveQueryName(name string) bool {
	switch strings.ToLower(name) {
	case "key", "api_key", "apikey", "token":
		return true
	default:
		return false
	}
}

func getContext(ctx context.Context, requestURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	return HTTPClient.Do(req)
}
