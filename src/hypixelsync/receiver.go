package hypixelsync

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"skycrypt/src/db"
	"skycrypt/src/store"

	"github.com/gofiber/fiber/v3"
	"github.com/redis/go-redis/v9"
)

// Accepted items wait in a Redis list for the workers, which decode and store them, so the request only checks the
// batch and answers.
const (
	inboxKey = "hypixelsync:in"
	inboxTTL = time.Hour
	// Keeps the newest items when storing falls behind.
	inboxCap = 50_000

	maxClockDrift = 5 * time.Minute
	// Older items aren't worth storing; anything this old is already out of date on both sides.
	maxItemAge = 24 * time.Hour

	summaryInterval = time.Minute

	receiveWorkers = 2
	receiveBatch   = 16
	ingestTimeout  = time.Minute
)

// Handler accepts a batch from a partner: 401 for a missing or wrong API-KEY, 400 for a malformed batch, and an
// empty 202 once it is queued.
func Handler() fiber.Handler {
	return func(c fiber.Ctx) error {
		project, err := receivingProject(c.Get("API-KEY"))
		if err != nil {
			fmt.Printf("[HYPIXELSYNC] refused a batch from %s: missing or invalid API-KEY\n", c.IP())
			return c.SendStatus(fiber.StatusUnauthorized)
		}

		size := len(c.Body())
		items, err := parseBatch(c.Body(), time.Now())
		if err != nil {
			fmt.Printf("[HYPIXELSYNC] rejected a %s batch from %s: %v\n", formatBytes(size), project.Name, err)
			return c.Status(fiber.StatusBadRequest).SendString(err.Error())
		}
		if err := queueItems(c.Context(), items); err != nil {
			fmt.Printf("[HYPIXELSYNC] could not queue a %s batch from %s: %v\n", formatBytes(size), project.Name, err)
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		fmt.Printf("[HYPIXELSYNC] received %d responses (%s) from %s: %s\n", len(items), formatBytes(size), project.Name, countByEndpoint(items))
		c.Status(fiber.StatusAccepted)
		return nil
	}
}

// parseBatch checks the envelope and every item; one bad item rejects the batch.
func parseBatch(body []byte, now time.Time) ([]Item, error) {
	var b batch
	if err := syncJSON.Unmarshal(body, &b); err != nil {
		return nil, errors.New("body is not a valid batch")
	}
	if b.Data == nil {
		return nil, errors.New("data is missing")
	}
	for i := range b.Data {
		if err := checkItem(&b.Data[i], now); err != nil {
			return nil, fmt.Errorf("data[%d]: %w", i, err)
		}
	}
	return b.Data, nil
}

func checkItem(item *Item, now time.Time) error {
	e, ok := endpointByName(item.Endpoint)
	if !ok {
		return errors.New("unknown endpoint")
	}
	if item.FetchedAt.IsZero() {
		return errors.New("fetchedAt is missing")
	}
	if item.FetchedAt.After(now.Add(maxClockDrift)) {
		return errors.New("fetchedAt is more than 5 minutes in the future")
	}
	id, ok := cleanUUID(item.Query[e.query])
	if !ok {
		return fmt.Errorf("query.%s is missing or not a UUID", e.query)
	}
	item.Query = map[string]string{e.query: id}
	if item.Payload == "" {
		return errors.New("payload is missing")
	}
	return nil
}

// cleanUUID accepts the dashed and undashed forms and returns the undashed lowercase one Hypixel uses.
func cleanUUID(value string) (string, bool) {
	clean := strings.ToLower(strings.ReplaceAll(value, "-", ""))
	if len(clean) != 32 {
		return "", false
	}
	if _, err := hex.DecodeString(clean); err != nil {
		return "", false
	}
	return clean, true
}

func queueItems(ctx context.Context, items []Item) error {
	if len(items) == 0 {
		return nil
	}
	client, err := db.Redis()
	if err != nil {
		return err
	}
	values := make([]any, len(items))
	for i := range items {
		encoded, err := syncJSON.Marshal(&items[i])
		if err != nil {
			return err
		}
		values[i] = encoded
	}
	ctx = context.WithoutCancel(ctx)
	pipe := client.Pipeline()
	pipe.RPush(ctx, inboxKey, values...)
	pipe.LTrim(ctx, inboxKey, -inboxCap, -1)
	pipe.Expire(ctx, inboxKey, inboxTTL)
	_, err = pipe.Exec(ctx)
	return err
}

// StartReceiver stores queued items from partners. Items go straight to the store, never through the Hypixel cache or Offer, so nothing received is sent on.
func StartReceiver() {
	if !ReceiveEnabled() {
		return
	}
	for range receiveWorkers {
		go receiveWorker()
	}
	go func() {
		for range time.Tick(summaryInterval) {
			if line := stats.summary(); line != "" {
				fmt.Printf("[HYPIXELSYNC] last %s: %s\n", summaryInterval, line)
			}
		}
	}()
}

func receiveWorker() {
	for {
		client, err := db.Redis()
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		ctx := context.Background()
		values, err := client.LPopCount(ctx, inboxKey, receiveBatch).Result()
		if err != nil || len(values) == 0 {
			if err != nil && !errors.Is(err, redis.Nil) {
				fmt.Printf("[HYPIXELSYNC] could not read received items: %v\n", err)
			}
			time.Sleep(time.Second)
			continue
		}
		for _, value := range values {
			endpoint, result, err := ingestItem(ctx, []byte(value), time.Now())
			stats.record(endpoint, result)
			if err != nil {
				fmt.Printf("[HYPIXELSYNC] could not store a received %s response: %v\n", endpoint, err)
			}
		}
	}
}

// ingestItem stores one queued item and says what became of it. endpoint is empty when the item can't be read.
func ingestItem(ctx context.Context, value []byte, now time.Time) (endpoint string, result outcome, err error) {
	var item Item
	if err := syncJSON.Unmarshal(value, &item); err != nil {
		return "", outcomeFailed, err
	}
	e, ok := endpointByName(item.Endpoint)
	if !ok {
		return "", outcomeFailed, fmt.Errorf("unknown endpoint %q", item.Endpoint)
	}
	if now.Sub(item.FetchedAt) > maxItemAge {
		return e.name, outcomeTooOld, nil
	}
	body, err := decodePayload(item.Payload)
	if err != nil {
		return e.name, outcomeFailed, fmt.Errorf("payload: %w", err)
	}
	if err := store.CheckInflated(body, maxBodyBytes); err != nil {
		return e.name, outcomeFailed, fmt.Errorf("payload: %w", err)
	}
	if !successful(body) {
		return e.name, outcomeUnsuccessful, nil
	}
	ctx, cancel := context.WithTimeout(ctx, ingestTimeout)
	defer cancel()
	if err := store.IngestFetched(ctx, e.kind, item.Query[e.query], body, item.FetchedAt); err != nil {
		return e.name, outcomeFailed, err
	}
	return e.name, outcomeStored, nil
}
