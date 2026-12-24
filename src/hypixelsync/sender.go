package hypixelsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"skycrypt/src/db"
	"skycrypt/src/telemetry"

	"github.com/redis/go-redis/v9"
)

// Each sending partner has an outbox: a Redis sorted set of the cache keys (profiles:<uuid>, garden:<profile>, ...)
// fetched fresh from Hypixel, scored by fetch time. The body is read back from the cache when the batch is built,
// so children only add a key. Fetching a player again before the next send only moves the score forward, and the
// cache then holds that newer body, so the pair stays consistent.
const (
	outboxPrefix = "hypixelsync:out:"
	// The outbox outlives a partner outage of this long; the cached bodies (5 minutes for profiles) mostly don't.
	outboxTTL = time.Hour
	// Keeps the newest entries when a partner is down for a while.
	outboxCap = 50_000

	sendInterval = time.Minute
	popBatch     = 64
	sendTimeout  = 2 * time.Minute
)

// maxBatchBytes is the partner's limit on one batch's encoded JSON. A variable so tests can lower it.
var maxBatchBytes = 64 << 20

var sendClient = &http.Client{Transport: telemetry.Transport(nil), Timeout: sendTimeout}

func outboxKey(project string) string { return outboxPrefix + project }

// Offer queues a body that was just fetched from Hypixel and cached under key for every partner that wants it.
// Only call it for fresh upstream responses: anything else would send stored or received data back out.
func Offer(ctx context.Context, key string) {
	list := Projects()
	if len(list) == 0 {
		return
	}
	kind, id, _ := strings.Cut(key, ":")
	e, ok := endpointByKind(kind)
	if !ok || id == "" {
		return
	}
	client, err := db.Redis()
	if err != nil {
		return
	}

	member := redis.Z{Score: float64(time.Now().UnixMilli()), Member: key}
	ctx = context.WithoutCancel(ctx)
	pipe := client.Pipeline()
	queued := false
	for i := range list {
		if !list[i].sends(e.name) {
			continue
		}
		outbox := outboxKey(list[i].Name)
		pipe.ZAddGT(ctx, outbox, member)
		pipe.Expire(ctx, outbox, outboxTTL)
		queued = true
	}
	if queued {
		_, _ = pipe.Exec(ctx)
	}
}

// StartSender sends each partner's outbox once a minute. Only the parent process runs it.
func StartSender() {
	for _, p := range Projects() {
		if !p.Send {
			continue
		}
		go func() {
			for range time.Tick(sendInterval) {
				if err := flush(context.Background(), p); err != nil {
					fmt.Printf("[HYPIXELSYNC] could not send to %s: %v\n", p.Name, err)
				}
			}
		}()
	}
}

// pending is the batch being built and the outbox entries it holds, to put back if sending it fails.
type pending struct {
	body    bytes.Buffer
	count   int
	members []redis.Z
}

func (b *pending) reset() {
	b.body.Reset()
	b.body.WriteString(`{"data":[`)
	b.count = 0
	b.members = b.members[:0]
}

func (b *pending) add(item []byte, member redis.Z) {
	if b.count > 0 {
		b.body.WriteByte(',')
	}
	b.body.Write(item)
	b.count++
	b.members = append(b.members, member)
}

// countByEndpoint describes the batch, for example "skyblock/profiles 120, player 40".
func (b *pending) countByEndpoint() string {
	counts := map[string]int{}
	for _, member := range b.members {
		key, _ := member.Member.(string)
		kind, _, _ := strings.Cut(key, ":")
		if e, ok := endpointByKind(kind); ok {
			counts[e.name]++
		}
	}
	parts := make([]string, 0, len(counts))
	for _, name := range endpointOrder(counts) {
		parts = append(parts, fmt.Sprintf("%s %d", name, counts[name]))
	}
	return strings.Join(parts, ", ")
}

// size is the encoded batch size once closed.
func (b *pending) size() int { return b.body.Len() + 2 }

// flush drains the outbox in batches of at most maxBatchBytes. A batch that can't be delivered goes back into the
// outbox for the next run.
func flush(ctx context.Context, p Project) error {
	client, err := db.Redis()
	if err != nil {
		return err
	}
	outbox := outboxKey(p.Name)
	// Over the cap, the oldest entries go first.
	client.ZRemRangeByRank(ctx, outbox, 0, -outboxCap-1)

	var b pending
	b.reset()
	for {
		popped, err := client.ZPopMin(ctx, outbox, popBatch).Result()
		if err != nil {
			return err
		}
		for i, member := range popped {
			item, ok := buildItem(ctx, member)
			if !ok {
				continue
			}
			if len(item)+len(`{"data":[]}`) > maxBatchBytes {
				fmt.Printf("[HYPIXELSYNC] skipped %v for %s: one response is over the batch limit\n", member.Member, p.Name)
				continue
			}
			if b.count > 0 && b.size()+1+len(item) > maxBatchBytes {
				if err := send(ctx, p, &b); err != nil {
					requeue(ctx, client, outbox, append(b.members, popped[i:]...))
					return err
				}
				b.reset()
			}
			b.add(item, member)
		}
		if len(popped) < popBatch {
			break
		}
	}
	if b.count == 0 {
		return nil
	}
	if err := send(ctx, p, &b); err != nil {
		requeue(ctx, client, outbox, b.members)
		return err
	}
	return nil
}

// buildItem reads the cached body behind an outbox entry and encodes it. Bodies that expired from the cache or
// that Hypixel answered with success: false are skipped.
func buildItem(ctx context.Context, member redis.Z) ([]byte, bool) {
	key, _ := member.Member.(string)
	kind, id, _ := strings.Cut(key, ":")
	e, ok := endpointByKind(kind)
	if !ok {
		return nil, false
	}
	body, err := db.GetBytesContext(ctx, key)
	if err != nil || len(body) == 0 || !successful(body) {
		return nil, false
	}
	item, err := syncJSON.Marshal(Item{
		Endpoint:  e.name,
		FetchedAt: time.UnixMilli(int64(member.Score)).UTC(),
		Query:     map[string]string{e.query: id},
		Payload:   encodePayload(body),
	})
	if err != nil {
		return nil, false
	}
	return item, true
}

func send(ctx context.Context, p Project, b *pending) error {
	b.body.WriteString("]}")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.Endpoint, bytes.NewReader(b.body.Bytes()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("API-KEY", p.Key)

	resp, err := sendClient.Do(req)
	if err != nil {
		// The error names the partner URL, which stays out of the logs.
		return errors.New("request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		fmt.Printf("[HYPIXELSYNC] sent %d responses (%s) to %s: %s\n", b.count, formatBytes(b.body.Len()), p.Name, b.countByEndpoint())
		return nil
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests:
		// A bad key or payload won't get better by sending it again, so the batch is dropped.
		fmt.Printf("[HYPIXELSYNC] %s refused a batch of %d responses with status %d\n", p.Name, b.count, resp.StatusCode)
		return nil
	default:
		return fmt.Errorf("%w: status %d", errRetry, resp.StatusCode)
	}
}

var errRetry = errors.New("partner unavailable, batch kept for the next send")

func requeue(ctx context.Context, client *redis.Client, outbox string, members []redis.Z) {
	if len(members) == 0 {
		return
	}
	pipe := client.Pipeline()
	pipe.ZAddGT(ctx, outbox, members...)
	pipe.Expire(ctx, outbox, outboxTTL)
	_, _ = pipe.Exec(ctx)
}
