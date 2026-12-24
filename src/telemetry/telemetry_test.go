package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const (
	testToken   = "frontend-shared-token"
	testTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	traceparent = "00-" + testTraceID + "-00f067aa0ba902b7-01"
)

// collector is a fake OTLP receiver. Strings and trace IDs are stored as is in protobuf, so tests search its bytes.
type collector struct {
	*httptest.Server
	mu     sync.Mutex
	bodies map[string][]byte
	key    string
}

func newCollector(t *testing.T) *collector {
	c := &collector{bodies: map[string][]byte{}}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Errorf("%s: %v", r.URL.Path, err)
			return
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Errorf("%s: %v", r.URL.Path, err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.bodies[r.URL.Path] = append(c.bodies[r.URL.Path], body...)
		c.key = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *collector) has(path, value string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Contains(c.bodies[path], []byte(value))
}

// start turns telemetry on and undoes everything it replaced when the test ends.
func start(t *testing.T, endpoint string) {
	t.Helper()
	stdout, logOutput := os.Stdout, log.Writer()
	t.Setenv("HYPERDX_OTLP_ENDPOINT", endpoint)
	t.Cleanup(func() {
		Shutdown()
		current.Store(nil)
		os.Stdout = stdout
		log.SetOutput(logOutput)
		if pipe := stdoutPipe.Swap(nil); pipe != nil {
			_ = pipe.writer.Close()
		}
		realStdout.Store(nil)
		secrets.Store(nil)
	})
	Init()
}

func TestOffWithoutEndpoint(t *testing.T) {
	stdout, logOutput := os.Stdout, log.Writer()
	start(t, "")

	if Enabled() || Core() != nil {
		t.Error("telemetry is on without an endpoint")
	}
	if os.Stdout != stdout || Stdout() != stdout || log.Writer() != logOutput {
		t.Error("output was replaced while telemetry is off")
	}
	Logger().Info("goes nowhere", Context(t.Context()))
	Shutdown()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("traceparent") != "" {
			t.Error("a trace header was sent while telemetry is off")
		}
	}))
	defer upstream.Close()
	res, err := (&http.Client{Transport: FrontendTransport()}).Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	next := func(context.Context, redis.Cmder) error { return redis.Nil }
	if err := RedisHook().ProcessHook(next)(t.Context(), redis.NewStringCmd(t.Context(), "get", "a:b")); !errors.Is(err, redis.Nil) {
		t.Errorf("Redis hook returned %v", err)
	}
	if allocs := testing.AllocsPerRun(100, func() { exportLine("[STORE] line") }); allocs != 0 {
		t.Errorf("a printed line costs %v allocations while telemetry is off", allocs)
	}
}

func TestInvalidEndpointStaysOff(t *testing.T) {
	start(t, "skycrypt-hyperdx:4318")
	if Enabled() {
		t.Error("telemetry is on with an endpoint that isn't a URL")
	}
}

func TestExport(t *testing.T) {
	t.Setenv("HYPERDX_API_KEY", "ingestion-key")
	t.Setenv("HYPIXEL_API_KEY", "hypixel-secret-key")
	t.Setenv("SERVER_API_TOKEN", testToken)
	t.Setenv("RELEASE_CHANNEL", "beta")
	t.Setenv("RELEASE_VERSION", "v9.8.7")
	t.Setenv("SOURCE_COMMIT", "0123456789abcdef")
	t.Setenv("HYPERDX_TRACE_SAMPLE_RATE", "0")
	received := newCollector(t)
	start(t, received.URL)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("traceparent"), testTraceID) {
			t.Errorf("traceparent = %q, want the request's trace", r.Header.Get("traceparent"))
		}
	}))
	defer upstream.Close()
	client := &http.Client{Transport: FrontendTransport()}

	app := fiber.New()
	app.Use(RequestMiddleware(true))
	app.Get("/api/stats/:name", func(c fiber.Ctx) error {
		ctx := c.Context()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL+"/v2/player?key=visitor-secret", nil)
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		_ = res.Body.Close()

		_ = RedisHook().ProcessHook(func(context.Context, redis.Cmder) error { return redis.Nil })(ctx, redis.NewStringCmd(ctx, "get", "playercache:private-name"))
		queryCtx := PostgresTracer{}.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT body\n\tFROM blobs WHERE id = $1", Args: []any{"private-argument"}})
		PostgresTracer{}.TraceQueryEnd(queryCtx, nil, pgx.TraceQueryEndData{Err: errors.New("query broke")})

		Logger().Debug("debug_record", Context(ctx), zap.String("key", "apikey:verify:abcdef0123"), zap.String("ip", "203.0.113.9"), zap.Error(errors.New("bad hypixel-secret-key")))
		return c.SendString("ok")
	})
	req := httptest.NewRequest(http.MethodGet, "/api/stats/Player%FF?key=visitor-secret", nil)
	req.Header.Set("X-API-Token", testToken)
	req.Header.Set("traceparent", traceparent)
	req.Header.Set("Cookie", "session=visitor-secret")
	if res, err := app.Test(req); err != nil || res.StatusCode != http.StatusOK {
		t.Fatal(res, err)
	}

	fmt.Printf("\033[31m[STORE] could not store a thing from 203.0.113.9\033[0m\n")
	fmt.Print("half a line, ")
	fmt.Println("then the rest")
	log.Printf("from the log package")
	Shutdown()

	traceID, _ := hex.DecodeString(testTraceID)
	for path, values := range map[string][]string{
		"/v1/logs": {
			"debug_record", "request_completed", string(traceID), "[STORE] could not store a thing from [IP]", "half a line, then the rest",
			"from the log package", "bad [REDACTED]", "apikey:verify:[REDACTED]",
		},
		"/v1/traces":  {string(traceID), "GET /api/stats/:name", "/v2/player", "playercache", "SELECT body FROM blobs WHERE id = $1", "query broke"},
		"/v1/metrics": {"http.server.request.duration", "http.client.request.duration", "db.client.operation.duration", "skycrypt.cache.lookups", "process.memory.usage"},
	} {
		for _, value := range append(values, "skycrypt-backend", "v9.8.7", "0123456", "beta") {
			if !received.has(path, value) {
				t.Errorf("%s is missing %q", path, value)
			}
		}
		for _, secret := range []string{"visitor-secret", "hypixel-secret-key", testToken, "ingestion-key", "203.0.113.9", "abcdef0123", "private-argument"} {
			if received.has(path, secret) {
				t.Errorf("%s contains %q", path, secret)
			}
		}
	}
	if received.has("/v1/traces", "private-name") {
		t.Error("a Redis key was traced")
	}
	if received.key != "ingestion-key" {
		t.Errorf("authorization = %q", received.key)
	}
}

func TestOnlyFrontendContinuesTraces(t *testing.T) {
	t.Setenv("SERVER_API_TOKEN", testToken)
	t.Setenv("HYPERDX_TRACE_SAMPLE_RATE", "0")
	received := newCollector(t)
	start(t, received.URL)

	app := fiber.New()
	app.Use(RequestMiddleware(false))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("traceparent", traceparent)
	if _, err := app.Test(req); err != nil {
		t.Fatal(err)
	}
	Shutdown()
	if len(received.bodies["/v1/traces"]) != 0 {
		t.Error("a caller without the frontend's token had its trace recorded")
	}
}

func TestRequestStatus(t *testing.T) {
	received := newCollector(t)
	start(t, received.URL)

	app := fiber.New()
	app.Use(RequestMiddleware(true))
	app.Get("/teapot", func(fiber.Ctx) error { return fiber.NewError(http.StatusTeapot, "short and stout") })
	for _, path := range []string{"/teapot", "/no/such/route"} {
		if _, err := app.Test(httptest.NewRequest(http.MethodGet, path, nil)); err != nil {
			t.Fatal(err)
		}
	}
	Shutdown()
	if !received.has("/v1/logs", "short and stout") || !received.has("/v1/metrics", "/teapot") {
		t.Error("the failed request was not recorded")
	}
	if received.has("/v1/metrics", "/no/such/route") || !received.has("/v1/metrics", "unmatched") {
		t.Error("an unknown path became a metric attribute")
	}
}

// A collector that accepts connections and never answers is worse than one that refuses them.
func TestDeadCollector(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = silent.Close() }()

	for name, endpoint := range map[string]string{"silent": "http://" + silent.Addr().String(), "refusing": "http://127.0.0.1:1"} {
		t.Run(name, func(t *testing.T) {
			began := time.Now()
			start(t, endpoint)
			if took := time.Since(began); took > 500*time.Millisecond {
				t.Errorf("Init took %v", took)
			}

			app := fiber.New()
			app.Use(RequestMiddleware(true))
			app.Get("/", func(c fiber.Ctx) error {
				for range 3 * logQueueSize {
					Logger().Debug("fills the queue")
				}
				return nil
			})
			began = time.Now()
			if res, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil), fiber.TestConfig{Timeout: 10 * time.Second}); err != nil || res.StatusCode != http.StatusOK {
				t.Fatal(res, err)
			}
			if took := time.Since(began); took > 2*time.Second {
				t.Errorf("a request that overfills the queue took %v", took)
			}

			began = time.Now()
			Shutdown()
			if took := time.Since(began); took > shutdownTimeout+time.Second {
				t.Errorf("Shutdown took %v", took)
			}
		})
	}
}

func TestScrub(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://user:database-password@db:5432/x")
	t.Setenv("REDIS_PASSWORD", "DEV")
	t.Setenv("HYPIXEL_DATA_SYNC", `[{"Name":"a","Key":"partner-key"}]`)
	loadSecrets()
	t.Cleanup(func() { secrets.Store(nil) })

	for in, want := range map[string]string{
		"plain text, DEV kept":                          "plain text, DEV kept",
		"profiles:0123456789abcdef":                     "profiles:0123456789abcdef",
		"auth failed for database-password":             "auth failed for [REDACTED]",
		"sent partner-key":                              "sent [REDACTED]",
		"redis://u:p4ss@host/0":                         "redis://u:[REDACTED]@host/0",
		"GET /x?a=1&api_key=abc&b=2":                    "GET /x?a=1&api_key=[REDACTED]&b=2",
		"key=abc":                                       "key=[REDACTED]",
		`{"password":"abc","b":1}`:                      `{"password":"[REDACTED]","b":1}`,
		"Authorization: Bearer abc.def":                 "Authorization:[REDACTED]",
		"cookie: a=b; c=d":                              "cookie:[REDACTED]",
		"x-api-key: abc":                                "x-api-key: [REDACTED]",
		"https://discord.com/api/webhooks/1/abc failed": "https://discord.com/api/webhooks/[REDACTED] failed",
		"could not verify API key: Post failed":         "could not verify API key: Post failed",
		"bad \xff byte":                                 "bad \uFFFD byte",
	} {
		if got := scrub(in); got != want {
			t.Errorf("scrub(%q) = %q, want %q", in, got, want)
		}
	}
	if got := len(scrub(strings.Repeat("x", 2*maxValueLength))); got != maxValueLength {
		t.Errorf("a long value kept %d bytes", got)
	}

	for in, want := range map[string]string{
		"from 203.0.113.9:4000":              "from [IP]:4000",
		"from 2a01:4f8::1, twice":            "from [IP], twice",
		"dial tcp 10.0.1.5:5432 at 12:30:45": "dial tcp 10.0.1.5:5432 at 12:30:45",
		"version 1.21.4.2.":                  "version [IP].",
	} {
		if got := scrubIPs(in); got != want {
			t.Errorf("scrubIPs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnvironment(t *testing.T) {
	for _, test := range []struct{ channel, dev, want string }{
		{"stable", "", "production"}, {"beta", "", "beta"}, {"", "", "production"}, {"", "true", "development"},
	} {
		t.Setenv("RELEASE_CHANNEL", test.channel)
		t.Setenv("DEV", test.dev)
		if got := environment(); got != test.want {
			t.Errorf("channel %q, DEV %q: %q, want %q", test.channel, test.dev, got, test.want)
		}
	}
}

func BenchmarkLog(b *testing.B) {
	b.Setenv("HYPERDX_OTLP_ENDPOINT", "http://127.0.0.1:1")
	p, err := newPipeline(b.Context(), "http://127.0.0.1:1", "")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		p.logger.Debug("redis_cache_hit", zap.String("key", "profiles:0123456789abcdef0123456789abcdef"), zap.Duration("duration", time.Millisecond), zap.Int("value_size", 1234))
	}
}
