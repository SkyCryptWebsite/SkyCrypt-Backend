package src

import (
	_ "embed"
	"fmt"
	"log"
	"os"
	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/api"
	"skycrypt/src/apikeys"
	"skycrypt/src/db"
	"skycrypt/src/hypixelsync"
	"skycrypt/src/lib"
	"skycrypt/src/routes"
	"skycrypt/src/store"
	"skycrypt/src/utility"
	"strings"
	"sync"
	"time"

	skyhelpernetworthgo "github.com/SkyCryptWebsite/SkyHelper-Networth-Go"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/compress"
	"github.com/gofiber/fiber/v3/middleware/etag"
	"github.com/gofiber/fiber/v3/middleware/static"
)

// SetupApplication loads everything the server needs.
func SetupApplication() error {
	timeNow := time.Now()

	redisHost := os.Getenv("REDIS_HOST")
	if redisHost == "" {
		redisHost = "localhost"
	}

	redisPort := os.Getenv("REDIS_PORT")
	if redisPort == "" {
		redisPort = "6379"
	}

	redisPassword := os.Getenv("REDIS_PASSWORD")
	redisAddr := fmt.Sprintf("%s:%s", redisHost, redisPort)

	err := db.InitRedis(redisAddr, redisPassword, 0)
	if err != nil {
		return fmt.Errorf("failed to connect to Redis: %v", err)
	}

	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		store.Start(databaseURL)
	} else {
		store.Disable("DATABASE_URL is not set")
	}

	if err := notenoughupdates.InitializeNEURepository(); err != nil {
		return fmt.Errorf("failed to initialize NEU repository: %v", err)
	}

	if err := notenoughupdates.ParseNEURepository(); err != nil {
		return fmt.Errorf("failed to parse NEU repository: %v", err)
	}
	notenoughupdates.StartInitialUpdate()

	notenoughupdates.StartUpdateLoop()
	apikeys.StartUsageSync()
	hypixelsync.StartSender()
	hypixelsync.StartReceiver()

	if err := api.LoadSkyBlockItems(); err != nil {
		return fmt.Errorf("error loading SkyBlock items: %v", err)
	}
	startItemsRefresh()

	if err := lib.StartCustomResources(); err != nil {
		return fmt.Errorf("failed to start custom resources: %v", err)
	}

	go func() {
		_, err := skyhelpernetworthgo.GetPrices(true, 0, 0)
		if err != nil {
			log.Printf("error fetching SkyHelper prices: %v", err)
		}
	}()

	go func() {
		_, err := skyhelpernetworthgo.GetItems(true, 0, 0)
		if err != nil {
			log.Printf("error fetching SkyHelper items: %v", err)
		}
	}()

	fmt.Printf("[SKYCRYPT] SkyCrypt initialized successfully in %s\n", time.Since(timeNow))

	if os.Getenv("DEV") != "true" {
		event := utility.Event{
			Level: utility.EventGood, Icon: utility.IconOnline, Title: "SkyCrypt is online",
			Text:  fmt.Sprintf("Started in **%s**.", time.Since(timeNow).Round(100*time.Millisecond)),
			Links: []utility.EventLink{{Label: "Open SkyCrypt", URL: utility.SiteURL}},
		}
		if on, reason := store.Status(); !on {
			event.Level, event.Icon = utility.EventWarning, utility.IconWarning
			event.Text += " Leaderboards and stored data are **off**."
			event.Code = reason
		}
		if commit := os.Getenv("SOURCE_COMMIT"); len(commit) == 40 {
			event.Links = append(event.Links, utility.EventLink{Label: "View commit", URL: "https://github.com/SkyCryptWebsite/SkyCrypt-Backend/commit/" + commit})
		}
		utility.ReportEvent(event)
	}

	return nil
}

// startItemsRefresh reloads Hypixel's item and collection constants, which were otherwise only read at startup.
// They come from Redis while they are cached there (12 hours) and from Hypixel after.
func startItemsRefresh() {
	go func() {
		for range time.Tick(6 * time.Hour) {
			if err := api.LoadSkyBlockItems(); err != nil {
				log.Printf("error refreshing SkyBlock items: %v", err)
			}
		}
	}()
}

func SetupRoutes(app *fiber.App) {
	app.Use(compress.New(compress.Config{
		Level: compress.LevelBestSpeed,
	}))

	// Without MaxAge Fiber sends no Cache-Control, and every icon on a page went back to the origin. Rendered files
	// are content-hashed or named after what they show, and are written atomically.
	app.Get("/assets*", static.New("assets", static.Config{MaxAge: 24 * 60 * 60}))
	app.Get("/cache*", static.New("cache", static.Config{MaxAge: 7 * 24 * 60 * 60, ModifyResponse: cacheStaticResponse}))

	if os.Getenv("DEV") != "true" {
		fmt.Println("[ENVIRONMENT] Running in production mode.")

		// Weak tags survive the compress middleware, which replaces strong ones with a hash of the compressed body.
		app.Use(etag.New(etag.Config{Weak: true}))
	}

	// api.shiiyu.moe serves the API reference at its root and the endpoints under /api.
	app.Get("/", apiReferenceHandler)

	api := app.Group("/api")

	// Raw routes stay out of the OpenAPI spec.
	if hypixelsync.ReceiveEnabled() {
		app.Post(hypixelsync.ReceivePath, hypixelsync.Handler())
	}

	humaAPI := routes.NewAPI(app, string(apiReferenceIntro))
	// Marshaled once, on the first request.
	spec := sync.OnceValues(humaAPI.OpenAPI().MarshalJSON)
	app.Get("/openapi.json", func(c fiber.Ctx) error {
		body, err := spec()
		if err != nil {
			return err
		}
		// The spec changes on every deploy, so browsers must revalidate it instead of guessing a cache lifetime.
		c.Set(fiber.HeaderCacheControl, "no-cache")
		c.Set(fiber.HeaderContentType, fiber.MIMEApplicationJSONCharsetUTF8)
		return c.Send(body)
	})
	api.Get("/openapi/", apiReferenceHandler)
	api.Get("/openapi/reference.js", apiReferenceScriptHandler)
}

// cacheStaticResponse keeps the week-long max-age for files whose URL fixes their bytes: hash= renders, and heads
// named after what they show. Other files in rendered/ and derived/ (the pack manifest) change
// in place, so clients revalidate them.
func cacheStaticResponse(c fiber.Ctx) error {
	path := c.Path()
	if !strings.Contains(path, "hash=") && (strings.HasPrefix(path, "/cache/rendered/") || strings.HasPrefix(path, "/cache/derived/")) {
		c.Set(fiber.HeaderCacheControl, "public, no-cache")
	}
	return nil
}

//go:embed api-reference/index.html
var apiReferenceHTML []byte

//go:embed api-reference/index.js
var apiReferenceJS []byte

//go:embed api-reference/api.md
var apiReferenceIntro []byte

func apiReferenceHandler(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, fiber.MIMETextHTMLCharsetUTF8)
	return c.Send(apiReferenceHTML)
}

func apiReferenceScriptHandler(c fiber.Ctx) error {
	c.Set(fiber.HeaderContentType, fiber.MIMETextJavaScriptCharsetUTF8)
	return c.Send(apiReferenceJS)
}
