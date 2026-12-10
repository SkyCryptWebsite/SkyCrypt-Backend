package hypixelsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"skycrypt/src/db"

	"github.com/gofiber/fiber/v3"
	"github.com/klauspost/compress/gzip"
)

const testUUID = "7da0c47581dc42b4962118f8049147b7"

func TestPayloadRoundTrip(t *testing.T) {
	body := []byte(`{"success":true,"profiles":[{"profile_id":"x","members":{}}],"note":"ü ✓"}`)
	got, err := decodePayload(encodePayload(body))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("round trip changed the body: %q", got)
	}

	// A payload from another gzip writer decodes too.
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, _ = writer.Write(body)
	_ = writer.Close()
	got, err = decodePayload(base64.StdEncoding.EncodeToString(buf.Bytes()))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("decode of external payload: %q, %v", got, err)
	}

	if _, err := decodePayload("not base64!"); err == nil {
		t.Fatal("bad base64 decoded")
	}
}

func TestSuccessful(t *testing.T) {
	cases := map[string]bool{
		`{"success":true,"player":{}}`:            true,
		`{"player":{},"success":true}`:            true,
		`{"success":false,"cause":"Invalid key"}`: false,
		`{"player":{}}`:                           false,
		`not json`:                                false,
	}
	for body, want := range cases {
		if got := successful([]byte(body)); got != want {
			t.Errorf("successful(%s) = %v, want %v", body, got, want)
		}
	}
}

func TestParseProjects(t *testing.T) {
	good := `[{"Name":"Partner","Endpoint":"https://example.com/batch","Key":"k","Send":true,"Receive":true,"SendEndpoints":["player","skyblock/profiles"]},
		{"Name":"ReceiveOnly","Key":"k2","Receive":true}]`
	list, err := parseProjects(good)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].sends("player") || list[0].sends("skyblock/museum") || list[1].sends("player") {
		t.Fatalf("unexpected projects: %+v", list)
	}

	all, err := parseProjects(`[{"Name":"A","Endpoint":"https://example.com","Key":"k","Send":true}]`)
	if err != nil || !all[0].sends("skyblock/garden") {
		t.Fatalf("empty SendEndpoints should send everything: %+v, %v", all, err)
	}

	bad := []string{
		`{}`,
		`[{"Key":"k"}]`,
		`[{"Name":"A"}]`,
		`[{"Name":"A","Key":"k"},{"Name":"A","Key":"k"}]`,
		`[{"Name":"A","Key":"k","Send":true,"Endpoint":"ftp://x"}]`,
		`[{"Name":"A","Key":"k","Send":true,"Endpoint":"https://x","SendEndpoints":["skyblock/auctions"]}]`,
	}
	for _, raw := range bad {
		if _, err := parseProjects(raw); err == nil {
			t.Errorf("parseProjects(%s) accepted a bad config", raw)
		}
	}
}

func TestParseBatch(t *testing.T) {
	now := time.Date(2026, 11, 29, 14, 40, 0, 0, time.UTC)
	item := func(endpoint, fetchedAt, query string) string {
		return `{"endpoint":"` + endpoint + `","fetchedAt":"` + fetchedAt + `","query":` + query + `,"payload":"H4sI"}`
	}
	ok := `{"data":[` + item("skyblock/profiles", "2026-11-29T14:35:20Z", `{"uuid":"7da0c475-81dc-42b4-9621-18f8049147b7"}`) + `,` +
		item("skyblock/museum", "2026-11-29T14:44:00.1234567+00:00", `{"profile":"`+testUUID+`"}`) + `]}`
	items, err := parseBatch([]byte(ok), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Query["uuid"] != testUUID || items[1].Query["profile"] != testUUID {
		t.Fatalf("unexpected items: %+v", items)
	}
	if _, err := parseBatch([]byte(`{"data":[]}`), now); err != nil {
		t.Fatalf("empty batch: %v", err)
	}

	bad := map[string]string{
		"not json":         `{"data":`,
		"no data":          `{}`,
		"unknown endpoint": `{"data":[` + item("skyblock/auctions", "2026-11-29T14:35:20Z", `{"uuid":"`+testUUID+`"}`) + `]}`,
		"wrong query":      `{"data":[` + item("skyblock/garden", "2026-11-29T14:35:20Z", `{"uuid":"`+testUUID+`"}`) + `]}`,
		"bad uuid":         `{"data":[` + item("player", "2026-11-29T14:35:20Z", `{"uuid":"notauuid"}`) + `]}`,
		"future":           `{"data":[` + item("player", "2026-11-29T14:46:00Z", `{"uuid":"`+testUUID+`"}`) + `]}`,
		"no fetchedAt":     `{"data":[{"endpoint":"player","query":{"uuid":"` + testUUID + `"},"payload":"x"}]}`,
		"no payload":       `{"data":[{"endpoint":"player","fetchedAt":"2026-11-29T14:35:20Z","query":{"uuid":"` + testUUID + `"}}]}`,
	}
	for name, body := range bad {
		if _, err := parseBatch([]byte(body), now); err == nil {
			t.Errorf("%s: batch accepted", name)
		}
	}
}

func testApp() *fiber.App {
	app := fiber.New()
	app.Post("/batch", Handler())
	return app
}

func post(t *testing.T, app *fiber.App, key, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/batch", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("API-KEY", key)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

func TestHandlerRejects(t *testing.T) {
	setProjects([]Project{
		{Name: "Partner", Key: "right", Receive: true},
		{Name: "SendOnly", Key: "sendonly", Send: true, Endpoint: "https://example.com"},
	})
	app := testApp()

	for _, key := range []string{"", "wrong", "sendonly"} {
		if status, _ := post(t, app, key, `{"data":[]}`); status != fiber.StatusUnauthorized {
			t.Errorf("key %q: status %d, want 401", key, status)
		}
	}
	if status, _ := post(t, app, "right", `{"data":[{"endpoint":"nope"}]}`); status != fiber.StatusBadRequest {
		t.Errorf("malformed batch: status %d, want 400", status)
	}
	// An empty batch needs no Redis.
	if status, body := post(t, app, "right", `{"data":[]}`); status != fiber.StatusAccepted || body != "" {
		t.Errorf("empty batch: status %d body %q, want an empty 202", status, body)
	}
}

// testRedis connects to SKYCRYPT_TEST_REDIS_ADDR (database 4) and empties it.
func testRedis(t *testing.T) {
	t.Helper()
	addr := os.Getenv("SKYCRYPT_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("SKYCRYPT_TEST_REDIS_ADDR is not set")
	}
	if err := db.InitRedis(addr, os.Getenv("SKYCRYPT_TEST_REDIS_PASSWORD"), 4); err != nil {
		t.Fatal(err)
	}
	client, err := db.Redis()
	if err != nil {
		t.Fatal(err)
	}
	if err := client.FlushDB(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.FlushDB(context.Background()).Err() })
}

// partner records the batches it gets and answers with status.
type partner struct {
	mu      sync.Mutex
	status  int
	keys    []string
	batches []batch
}

func (p *partner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	var b batch
	if r.Header.Get("Content-Type") != "application/json" || syncJSON.Unmarshal(body, &b) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	p.keys = append(p.keys, r.Header.Get("API-KEY"))
	p.batches = append(p.batches, b)
	w.WriteHeader(p.status)
}

func TestOfferAndFlush(t *testing.T) {
	testRedis(t)
	ctx := context.Background()
	remote := &partner{status: http.StatusServiceUnavailable}
	server := httptest.NewServer(remote)
	defer server.Close()
	project := Project{Name: "Partner", Endpoint: server.URL, Key: "secret", Send: true, SendEndpoints: []string{"skyblock/profiles", "skyblock/garden"}}
	setProjects([]Project{project})

	profiles := []byte(`{"success":true,"profiles":[]}`)
	garden := []byte(`{"success":true,"garden":{"uuid":"` + testUUID + `"}}`)
	_ = db.SetContext(ctx, "profiles:"+testUUID, profiles, 300)
	_ = db.SetContext(ctx, "garden:"+testUUID, garden, 300)
	_ = db.SetContext(ctx, "garden:ffffffffffffffffffffffffffffffff", []byte(`{"success":false}`), 300)
	_ = db.SetContext(ctx, "player:"+testUUID, []byte(`{"success":true}`), 300)
	Offer(ctx, "profiles:"+testUUID)
	Offer(ctx, "profiles:"+testUUID) // fetched twice: still one entry
	Offer(ctx, "garden:"+testUUID)
	Offer(ctx, "garden:ffffffffffffffffffffffffffffffff") // success: false
	Offer(ctx, "player:"+testUUID)                        // not in SendEndpoints
	Offer(ctx, "museum:"+testUUID)                        // not in SendEndpoints, not cached

	client, _ := db.Redis()
	if n := client.ZCard(ctx, outboxKey("Partner")).Val(); n != 3 {
		t.Fatalf("outbox has %d entries, want 3", n)
	}

	// The partner is down: the batch stays queued.
	if err := flush(ctx, project); err == nil {
		t.Fatal("flush to a failing partner returned no error")
	}
	if n := client.ZCard(ctx, outboxKey("Partner")).Val(); n != 2 {
		t.Fatalf("after a failed send the outbox has %d entries, want the 2 sendable ones", n)
	}

	remote.status = http.StatusAccepted
	if err := flush(ctx, project); err != nil {
		t.Fatal(err)
	}
	if n := client.ZCard(ctx, outboxKey("Partner")).Val(); n != 0 {
		t.Fatalf("outbox not drained: %d", n)
	}
	last := remote.batches[len(remote.batches)-1]
	if remote.keys[len(remote.keys)-1] != "secret" || len(last.Data) != 2 {
		t.Fatalf("unexpected delivery: keys %v, %d items", remote.keys, len(last.Data))
	}
	for _, item := range last.Data {
		body, err := decodePayload(item.Payload)
		if err != nil {
			t.Fatal(err)
		}
		switch item.Endpoint {
		case "skyblock/profiles":
			if item.Query["uuid"] != testUUID || !bytes.Equal(body, profiles) {
				t.Errorf("profiles item: %+v %s", item.Query, body)
			}
		case "skyblock/garden":
			if item.Query["profile"] != testUUID || !bytes.Equal(body, garden) {
				t.Errorf("garden item: %+v %s", item.Query, body)
			}
		default:
			t.Errorf("unexpected endpoint %s", item.Endpoint)
		}
		if time.Since(item.FetchedAt) > time.Minute || item.FetchedAt.Location() != time.UTC {
			t.Errorf("fetchedAt %v", item.FetchedAt)
		}
	}

	// A rejected batch is dropped, not retried.
	remote.status = http.StatusBadRequest
	Offer(ctx, "profiles:"+testUUID)
	if err := flush(ctx, project); err != nil {
		t.Fatal(err)
	}
	if n := client.ZCard(ctx, outboxKey("Partner")).Val(); n != 0 {
		t.Fatalf("rejected batch was kept: %d", n)
	}
}

func TestFlushSplitsBatches(t *testing.T) {
	testRedis(t)
	ctx := context.Background()
	remote := &partner{status: http.StatusAccepted}
	server := httptest.NewServer(remote)
	defer server.Close()
	project := Project{Name: "Partner", Endpoint: server.URL, Key: "secret", Send: true, SendEndpoints: []string{"player"}}
	setProjects([]Project{project})

	old := maxBatchBytes
	maxBatchBytes = 600
	t.Cleanup(func() { maxBatchBytes = old })

	ids := []string{
		"00000000000000000000000000000001", "00000000000000000000000000000002",
		"00000000000000000000000000000003", "00000000000000000000000000000004",
	}
	for _, id := range ids {
		_ = db.SetContext(ctx, "player:"+id, []byte(`{"success":true,"player":{"uuid":"`+id+`"}}`), 300)
		Offer(ctx, "player:"+id)
	}
	if err := flush(ctx, project); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, b := range remote.batches {
		total += len(b.Data)
	}
	if len(remote.batches) < 2 || total != len(ids) {
		t.Fatalf("got %d batches with %d items, want several batches with %d items", len(remote.batches), total, len(ids))
	}
}

func TestHandlerQueuesBatch(t *testing.T) {
	testRedis(t)
	setProjects([]Project{{Name: "Partner", Key: "right", Receive: true}})
	ctx := context.Background()

	body := []byte(`{"success":true,"player":{}}`)
	payload := encodePayload(body)
	batchBody := `{"data":[{"endpoint":"player","fetchedAt":"` + time.Now().UTC().Format(time.RFC3339) +
		`","query":{"uuid":"` + testUUID + `"},"payload":"` + payload + `"}]}`
	if status, out := post(t, testApp(), "right", batchBody); status != fiber.StatusAccepted || out != "" {
		t.Fatalf("status %d body %q, want an empty 202", status, out)
	}

	client, _ := db.Redis()
	values := client.LRange(ctx, inboxKey, 0, -1).Val()
	if len(values) != 1 {
		t.Fatalf("inbox has %d items, want 1", len(values))
	}
	var item Item
	if err := syncJSON.Unmarshal([]byte(values[0]), &item); err != nil {
		t.Fatal(err)
	}
	got, err := decodePayload(item.Payload)
	if err != nil || !bytes.Equal(got, body) || item.Query["uuid"] != testUUID {
		t.Fatalf("queued item %+v: %s, %v", item, got, err)
	}
	// Storing it must not queue anything to send back.
	if endpoint, result, err := ingestItem(ctx, []byte(values[0]), time.Now()); err != nil || endpoint != "player" || result != outcomeStored {
		t.Fatalf("ingestItem = %q, %v, %v", endpoint, result, err)
	}
	if keys := client.Keys(ctx, outboxPrefix+"*").Val(); len(keys) != 0 {
		t.Fatalf("received data was queued to send: %v", keys)
	}
}

func TestReceiveSummary(t *testing.T) {
	s := &receiveStats{}
	if s.summary() != "" {
		t.Fatal("empty stats gave a summary")
	}
	s.record("skyblock/profiles", outcomeStored)
	s.record("skyblock/profiles", outcomeStored)
	s.record("player", outcomeStored)
	s.record("skyblock/garden", outcomeFailed)
	s.record("", outcomeFailed)
	want := "stored 3 (player 1, skyblock/profiles 2), failed 2 (skyblock/garden 1, unreadable 1)"
	if got := s.summary(); got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if s.summary() != "" {
		t.Fatal("summary didn't reset the counts")
	}

	items := []Item{{Endpoint: "skyblock/museum"}, {Endpoint: "player"}, {Endpoint: "skyblock/museum"}}
	if got := countByEndpoint(items); got != "player 1, skyblock/museum 2" {
		t.Fatalf("countByEndpoint = %q", got)
	}
	if got := formatBytes(3 << 20); got != "3.0 MiB" {
		t.Fatalf("formatBytes = %q", got)
	}
}
