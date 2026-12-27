package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"skycrypt/src"
	"skycrypt/src/db"
	"skycrypt/src/forensics"
	"skycrypt/src/hypixelsync"
	"skycrypt/src/routes"
	"skycrypt/src/security"
	"skycrypt/src/telemetry"
	"skycrypt/src/utility"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/cors"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/joho/godotenv"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"
)

func main() {
	err := godotenv.Load()
	if err != nil {
		fmt.Println("[SKYCRYPT] No .env file found, relying on environment variables")
	}
	// Before anything else logs, and deferred first so it also sends what a failed setup logged.
	telemetry.Init()
	defer telemetry.Shutdown()

	configureMemoryLimit()

	if utility.IsForensicsEnabled() {
		forensics.InitLogger()
		defer forensics.Sync()

		forensics.InitErrorTracker()
		forensics.InitCriticalPathAnalyzer()
		forensics.InitNPlus1Detector()
		forensics.EnableContentionProfiles()

		forensics.Logger.Info("application_starting",
			zap.String("phase", "init"),
		)

		runtimeMonitor := forensics.NewRuntimeMonitor()
		go runtimeMonitor.Start()
		go forensics.StartResourceMonitor()
		go forensics.GlobalErrorTracker.StartPeriodicSummary()
		go forensics.GlobalCPAnalyzer.StartPeriodicReport()
		go forensics.GlobalNPlus1Detector.CleanupOldPatterns()
		go forensics.LogCacheStatsPeriodically(nil)
	}

	err = src.SetupApplication()
	if err != nil {
		if utility.IsForensicsEnabled() {
			// Not PrintFatal: that exits at once, before the deferred flushes. The panic below ends the process.
			forensics.PrintError(fmt.Sprintf("Application setup failed: %v", err), zap.Error(err))
		} else {
			telemetry.Logger().Error("Application setup failed", zap.Error(err))
		}

		panic(err)
	}

	// fasthttp keeps each request's body buffer for reuse. A data sync batch leaves one of up to 128 MB, so drop those
	// over 1 MB. Responses stay unlimited.
	fasthttp.SetBodySizePoolLimit(1<<20, -1)

	app := fiber.New(newAppConfig())

	app.Use(telemetry.RequestMiddleware(!utility.IsForensicsEnabled()))

	// Before recover, so a recovered panic is still traced.
	if utility.IsForensicsEnabled() {
		app.Use(forensics.RequestTracingMiddleware())
	}

	app.Use(newRecoverMiddleware())
	app.Use(cors.New())

	src.SetupRoutes(app)

	shutdownDone := make(chan struct{})
	go shutdownOnSignal(app, shutdownDone)

	if err := app.Listen(":" + listenPort()); err != nil {
		panic(err)
	}

	// Listen returns as soon as the listener closes, while requests may still be draining. Returning from main
	// would end the process and cut them off, so wait for the drain before closing the databases.
	<-shutdownDone

	db.ClosePostgres()
	db.CloseRedis()
}

// newAppConfig returns the Fiber settings for the API server.
func newAppConfig() fiber.Config {
	return fiber.Config{
		ServerHeader:              "",    // Remove server header for slight perf gain
		DisableKeepalive:          false, // Keep connections alive
		DisableDefaultDate:        true,  // Disable date header
		DisableDefaultContentType: false,
		BodyLimit:                 bodyLimit(),
		ReadBufferSize:            32 << 10, // Caps request header size; the frontend forwards browser cookies, so match Cloudflare's 32KB
		WriteBufferSize:           4096,
		ReadTimeout:               15 * time.Second,
		WriteTimeout:              30 * time.Second,
		IdleTimeout:               120 * time.Second,
		// Fiber's default is 256K open connections. Keep-alive connections each hold their buffers, so the server stops
		// accepting long before that would exhaust its memory.
		Concurrency: 16 << 10,
		// Decode route parameters, so a search for "giant sword" doesn't reach the handler as "giant%20sword".
		UnescapePath: true,
	}
}

// bodyLimit is 10 MB, or 100 MB when a Hypixel data sync partner may send us batches: they split them at about
// 90 MiB. Fiber has no per-route limit, so the larger one then applies to every route.
func bodyLimit() int {
	if hypixelsync.ReceiveEnabled() {
		return 100 << 20
	}
	return 10 << 20
}

// newRecoverMiddleware logs panics with their stack and answers clients with a generic 500.
func newRecoverMiddleware() fiber.Handler {
	return recover.New(recover.Config{
		EnableStackTrace: true,
		StackTraceHandler: func(c fiber.Ctx, err any) {
			stack := debug.Stack()
			panicDetail := security.RedactString(fmt.Sprintf("%v", err))
			redactedStack := security.RedactString(string(stack))
			redactedURL := forensics.RedactURL(c.OriginalURL())
			// To stderr, which telemetry doesn't export line by line: the record below has it in one piece.
			fmt.Fprintf(os.Stderr, "\033[31m\n========== FATAL PANIC ==========\nPANIC: %s\n\nSTACK TRACE:\n%s\n==================================\033[0m\n", panicDetail, redactedStack)

			logger := telemetry.Logger()
			if utility.IsForensicsEnabled() {
				logger = forensics.Logger
			}
			logger.Error("panic_recovered",
				telemetry.Context(c.Context()),
				zap.String("error", panicDetail),
				zap.String("url", redactedURL),
				zap.String("method", c.Method()),
				zap.String("stack_trace", redactedStack),
			)

			// Reported in the background so the 500 doesn't wait on Discord.
			go func() {
				utility.SendWebhook(redactedURL, panicDetail, []byte(redactedStack))
			}()

		},
		// The panic detail goes to logs and the webhook only, never to clients. Returning nil keeps the default
		// error handler from replacing this body with the panic message.
		PanicHandler: func(c fiber.Ctx, _ any) error {
			return c.Status(fiber.StatusInternalServerError).JSON(routes.InternalError(), "application/problem+json")
		},
	})
}

// shutdownOnSignal drains in-flight requests on SIGINT/SIGTERM.
func shutdownOnSignal(app *fiber.App, done chan<- struct{}) {
	defer close(done)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	if err := app.ShutdownWithTimeout(10 * time.Second); err != nil {
		fmt.Printf("[SKYCRYPT] shutdown failed: %v\n", err)
	}
}

// listenPort is PORT, or 8080. A second backend can run next to the usual one in development.
func listenPort() string {
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return port
	}
	return "8080"
}

// configureMemoryLimit gives Go's garbage collector the container's memory budget as its limit.
func configureMemoryLimit() {
	limit := memoryBudget()
	if limit <= 0 {
		return
	}
	debug.SetMemoryLimit(limit)
	fmt.Printf("[SKYCRYPT] memory limit %d MiB\n", limit>>20)
}

// memoryBudget is SKYCRYPT_MEMORY_LIMIT (such as "7GiB"), or else 90% of the container's cgroup limit. 0 means no
// limit is known.
func memoryBudget() int64 {
	if value := strings.TrimSpace(os.Getenv("SKYCRYPT_MEMORY_LIMIT")); value != "" {
		if limit, ok := parseBytes(value); ok {
			return limit
		}
		fmt.Printf("[SKYCRYPT] invalid SKYCRYPT_MEMORY_LIMIT %q; ignoring it\n", value)
	}
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		limit, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
		// "max", or cgroup v1's near-int64 value, means no limit.
		if err != nil || limit <= 0 || limit > 1<<50 {
			return 0
		}
		return limit / 10 * 9
	}
	return 0
}

// parseBytes reads a size such as "7GiB", "512MiB" or a plain number of bytes.
func parseBytes(value string) (int64, bool) {
	units := []struct {
		suffix string
		size   int64
	}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}}
	for _, unit := range units {
		if number, ok := strings.CutSuffix(value, unit.suffix); ok {
			n, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
			if err != nil || n <= 0 {
				return 0, false
			}
			return int64(n * float64(unit.size)), true
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return n, err == nil && n > 0
}
