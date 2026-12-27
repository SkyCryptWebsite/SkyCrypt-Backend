package lib

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"skycrypt/src/utility"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer"
	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"
)

var customResourceRenderer *mr.Renderer

var itemTextureCache = make(map[string]AppliedItemTexture)

// orderedTextureCache holds the answers for ordered pack stacks (keys starting with orderedPackSignaturePrefix).
// Every new render drops them, so they live apart from itemTextureCache: dropping them is then a new map instead of
// a scan of the whole cache under the write lock, which held up every texture lookup in production.
var orderedTextureCache = make(map[string]AppliedItemTexture)
var itemTextureCacheMu sync.RWMutex
var renderedTextureIndexCacheDirMu sync.Mutex
var renderedTextureIndexCacheDir string
var customResourceRendererMu sync.Mutex
var resourcePackConfigsOnce sync.Once
var resourcePackConfigs []models.ResourcePackConfig
var resourcePackConfigsErr error

var vanillaAssetsMu sync.RWMutex
var vanillaAssets *vanillaAssetIndex
var itemTextureResolutionGroup singleflight.Group

const (
	renderedResourcePackManifestSchemaVersion  = 2
	renderedResourcePackManifestRendererModule = "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer@v0.3.4|custom-model-pack-filter-v3"
	renderedResourcePackManifestFileName       = "resourcepacks-manifest.json"

	vanillaPackID = "vanilla"
	// skyBlockRenderPrefix starts the file name of every render made for a SkyBlock item ID.
	skyBlockRenderPrefix = "skyblock="
)

type customResourceRendererSettings struct {
	CacheDir          string
	ResourcePacksPath string
	AssetsPath        string
}

type AppliedItemTexture struct {
	Texture     string
	TexturePack string
}

type ItemTextureInput struct {
	ID           string
	ItemModel    string
	SkyBlockID   string
	NumericID    int
	Damage       int
	Texture      string
	DisplayColor int
	SkullOwner   *skycrypttypes.SkullOwner
	Tag          any
}

type TextureApplyContext struct {
	EnabledPackIDs       []string
	EnabledPackSet       map[string]struct{}
	PackSignature        string
	DisableRuntimeRender bool
	Stats                *TextureApplyStats
}

type TextureApplyStats struct {
	CacheHits            int
	CacheMisses          int
	RenderAttempts       int
	RuntimeRenderSkipped int
}

type resourcePackMeta struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Author   string `json:"author"`
	URL      string `json:"url"`
	Icon     string `json:"icon"`
	Priority int    `json:"priority"`
}

type renderedResourcePackManifest struct {
	SchemaVersion   int                         `json:"schemaVersion"`
	GeneratedAtUnix int64                       `json:"generatedAtUnix"`
	RendererModule  string                      `json:"rendererModule"`
	ItemIDHash      string                      `json:"itemIdHash"`
	ItemIDCount     int                         `json:"itemIdCount"`
	Packs           []renderedResourcePackEntry `json:"packs"`
	// ReplacedFiles are renders the last pre-render replaced while the server was running; the next start deletes them.
	ReplacedFiles []string `json:"replacedFiles,omitempty"`
}

type renderedResourcePackEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	Version     string `json:"version,omitempty"`
	MetaHash    string `json:"metaHash,omitempty"`
	ArchiveHash string `json:"archiveHash,omitempty"`
	ArchiveName string `json:"archiveName,omitempty"`
	// RenderedCount is the number of SkyBlock items the pre-render wrote for this pack.
	RenderedCount int `json:"renderedCount,omitempty"`
}

func debugFilenameIdentifier(value string) string {
	value = strings.TrimSuffix(strings.TrimSpace(value), ".webp")
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "minecraft_") {
		return "minecraft:" + strings.TrimPrefix(value, "minecraft_")
	}
	return strings.ReplaceAll(value, "_", ":")
}

func resolveCustomResourceRendererConfig() (customResourceRendererSettings, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return customResourceRendererSettings{}, fmt.Errorf("failed to get current working directory: %v", err)
	}

	cacheDir := filepath.Join(cwd, "cache")
	resourcePacksPath := filepath.Join(cwd, "assets", "resourcepacks")
	return customResourceRendererSettings{
		CacheDir:          cacheDir,
		ResourcePacksPath: resourcePacksPath,
		AssetsPath:        filepath.Join(resourcePacksPath, "Vanilla", "assets", "minecraft"),
	}, nil
}

func currentCustomResourceRenderer() *mr.Renderer {
	customResourceRendererMu.Lock()
	renderer := customResourceRenderer
	customResourceRendererMu.Unlock()
	return renderer
}

// StartCustomResources starts the renderer and pre-renders the resource packs that changed since the last start. It
// returns before the pre-render is done, and the server uses the earlier renders and live renders until then.
func StartCustomResources() error {
	timeNow := time.Now()
	config, err := resolveCustomResourceRendererConfig()
	if err != nil {
		return err
	}
	if err := normalizeResourcePackJSON(config.ResourcePacksPath); err != nil {
		return fmt.Errorf("[CUSTOM_RESOURCES] Failed to normalize resource-pack JSON: %v", err)
	}

	// Creating the renderer wipes an outdated cache folder, so it comes before prepareSkyBlockPreRender reads the folder.
	renderer, err := newRendererForPackIDs(config.CacheDir, config.ResourcePacksPath, config.AssetsPath, defaultResourcePackIDs(), true)
	if err != nil {
		return fmt.Errorf("[CUSTOM_RESOURCES] Failed to initialize SkyCrypt renderer: %v", err)
	}
	customResourceRendererMu.Lock()
	customResourceRenderer = renderer
	customResourceRendererMu.Unlock()
	fmt.Printf("[CUSTOM_RESOURCES] Started SkyCrypt renderer instance in %s\n", time.Since(timeNow))

	preRender, err := prepareSkyBlockPreRender(config, preRenderSkyBlockItemIDs())
	if err != nil {
		return err
	}

	timeNowv2 := time.Now()
	loaded, err := reloadRenderedTextureIndex(config.CacheDir)
	if err != nil {
		return fmt.Errorf("[CUSTOM_RESOURCES] Failed to read cache directory: %v", err)
	}
	fmt.Printf("[CUSTOM_RESOURCES] Loaded %s cached textures from %s in %s\n", utility.AddCommas(loaded), filepath.Join(config.CacheDir, "rendered"), time.Since(timeNowv2))

	if preRender != nil {
		go func() {
			if err := preRender.run(); err != nil {
				fmt.Printf("%v\n", err)
			}
		}()
	}

	fmt.Printf("[CUSTOM_RESOURCES] SkyCrypt renderer initialized successfully with %s textures in %s\n", utility.AddCommas(itemTextureCacheLen()), time.Since(timeNow))

	return nil
}

// skyBlockPreRender is one pre-render of the packs whose renders are missing or out of date.
type skyBlockPreRender struct {
	config   customResourceRendererSettings
	manifest renderedResourcePackManifest
	packIDs  []string
	itemIDs  []string
	// earlierFiles are the renders of packIDs from before this pre-render.
	earlierFiles []string
}

// prepareSkyBlockPreRender compares cache/rendered with the resource packs and returns the pre-render that is needed, or
// nil. It also deletes what must not be served any more, so it has to run before the server listens.
func prepareSkyBlockPreRender(config customResourceRendererSettings, itemIDs []string) (*skyBlockPreRender, error) {
	renderedDir := filepath.Join(config.CacheDir, "rendered")
	manifest, err := buildRenderedResourcePackManifest(config.ResourcePacksPath, itemIDs)
	if err != nil {
		return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to build resource pack pre-render manifest: %v", err)
	}

	saved, manifestErr := readRenderedResourcePackManifest(config.CacheDir)
	if saved != nil {
		if err := removeRenderedFiles(renderedDir, saved.ReplacedFiles); err != nil {
			return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to clean replaced rendered textures: %v", err)
		}
	}
	names, err := readRenderedTextureNames(renderedDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to read cache directory: %v", err)
	}
	renderedCounts := renderedSkyBlockCounts(names)

	packIDs, reason := packsToPreRender(manifest, saved, renderedCounts)
	if forceSkyBlockPreRender() {
		packIDs, reason = defaultResourcePackIDs(), "forced by SKYCRYPT_FORCE_RESOURCEPACK_PRERENDER"
	} else if manifestErr != nil {
		reason = fmt.Sprintf("manifest cannot be read: %v", manifestErr)
	}
	if len(packIDs) == 0 {
		fmt.Printf("[CUSTOM_RESOURCES] Skipping SkyBlock pre-render; resource pack manifest is current (%s)\n", reason)
		return nil, nil
	}
	fmt.Printf("[CUSTOM_RESOURCES] SkyBlock pre-render required for %s; %s\n", strings.Join(packIDs, ", "), reason)

	// The pre-render doesn't write renders that aren't for a SkyBlock ID, and the renderer reuses the ones it finds, so
	// they go now and are rendered again on demand.
	preRender := &skyBlockPreRender{config: config, manifest: manifest, packIDs: packIDs, itemIDs: itemIDs}
	var otherFiles []string
	for _, name := range renderedPackFiles(names, packIDs) {
		if strings.HasPrefix(name, skyBlockRenderPrefix) {
			preRender.earlierFiles = append(preRender.earlierFiles, name)
		} else {
			otherFiles = append(otherFiles, name)
		}
	}
	if err := removeRenderedFiles(renderedDir, otherFiles); err != nil {
		return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to clean stale rendered textures: %v", err)
	}

	for i, pack := range preRender.manifest.Packs {
		if saved != nil && !slices.Contains(packIDs, pack.ID) {
			for _, savedPack := range saved.Packs {
				if savedPack.ID == pack.ID {
					preRender.manifest.Packs[i].RenderedCount = savedPack.RenderedCount
				}
			}
		}
	}
	setPacksAwaitingRenders(packsWithoutRenders(packIDs, saved, renderedCounts))
	return preRender, nil
}

// run renders the packs, then switches the index to the new renders and records them in the manifest. The replaced files
// stay until the next start, because pages and caches still point at them.
func (p *skyBlockPreRender) run() error {
	options := mr.PreRenderOptions{Overwrite: true}
	timeNow := time.Now()
	rendered, err := warmConfiguredSkyBlockTexturesWithResult(context.Background(), p.config.CacheDir, p.config.ResourcePacksPath, p.config.AssetsPath, p.packIDs, p.itemIDs, options)
	if err != nil {
		return err
	}

	replaced := slices.DeleteFunc(slices.Clone(p.earlierFiles), func(name string) bool {
		_, kept := rendered[name]
		return kept
	})
	setReplacedRenders(replaced)
	p.manifest.ReplacedFiles = replaced

	loaded, err := reloadRenderedTextureIndex(p.config.CacheDir)
	if err != nil {
		return fmt.Errorf("[CUSTOM_RESOURCES] Failed to reload rendered texture index after warm: %v", err)
	}
	renderedCounts := renderedSkyBlockCounts(slices.Collect(maps.Keys(rendered)))
	for i, pack := range p.manifest.Packs {
		if slices.Contains(p.packIDs, pack.ID) {
			p.manifest.Packs[i].RenderedCount = renderedCounts[canonicalPackAlias(pack.ID)]
		}
	}
	p.manifest.GeneratedAtUnix = time.Now().Unix()
	if err := writeRenderedResourcePackManifest(p.config.CacheDir, p.manifest); err != nil {
		return fmt.Errorf("[CUSTOM_RESOURCES] Failed to write resource pack pre-render manifest: %v", err)
	}
	fmt.Printf("[CUSTOM_RESOURCES] Pre-rendered %s in %s; replaced %s renders, %s textures indexed\n", strings.Join(p.packIDs, ", "), time.Since(timeNow), utility.AddCommas(len(replaced)), utility.AddCommas(loaded))
	return nil
}

// packsAwaitingRenders holds the canonical IDs of packs being pre-rendered that have no earlier renders to serve.
var packsAwaitingRenders atomic.Pointer[map[string]struct{}]

func setPacksAwaitingRenders(packIDs []string) {
	if len(packIDs) == 0 {
		packsAwaitingRenders.Store(nil)
		return
	}
	awaiting := make(map[string]struct{}, len(packIDs))
	for _, packID := range packIDs {
		awaiting[canonicalPackAlias(packID)] = struct{}{}
	}
	packsAwaitingRenders.Store(&awaiting)
}

func packAwaitsRenders(packID string) bool {
	awaiting := packsAwaitingRenders.Load()
	if awaiting == nil {
		return false
	}
	_, ok := (*awaiting)[canonicalPackAlias(packID)]
	return ok
}

// packRendersReady records that the pre-render finished packID.
func packRendersReady(packID string) {
	awaiting := packsAwaitingRenders.Load()
	if awaiting == nil {
		return
	}
	left := maps.Clone(*awaiting)
	delete(left, canonicalPackAlias(packID))
	packsAwaitingRenders.Store(&left)
}

func normalizeResourcePackJSON(resourcePacksPath string) error {
	return filepath.WalkDir(resourcePacksPath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".json") {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var decoded any
		if json.Unmarshal(data, &decoded) == nil {
			return nil
		}

		decoder := json.NewDecoder(bytes.NewReader(data))
		var firstValue json.RawMessage
		if err := decoder.Decode(&firstValue); err != nil || !json.Valid(firstValue) {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(path, append(firstValue, '\n'), info.Mode())
	})
}

func newRendererForPackIDs(cacheDir string, resourcePacksPath string, assetsPath string, packIDs []string, preload bool) (*mr.Renderer, error) {
	return mr.NewRendererWithOptions(mr.Options{
		AssetsRoot:        assetsPath,
		ResourcePacksRoot: resourcePacksPath,
		PackIDs:           packIDsForRenderer(packIDs),
		Preload:           preload,
		CacheDir:          cacheDir,
		VerboseLogging:    false,
	})
}

func warmConfiguredSkyBlockTexturesWithResult(ctx context.Context, cacheDir string, resourcePacksPath string, assetsPath string, packIDs []string, itemIDs []string, options mr.PreRenderOptions) (map[string]struct{}, error) {
	rendered := map[string]struct{}{}
	for _, packID := range packIDs {
		renderer := currentCustomResourceRenderer()
		if len(rendererPackIDs(renderer)) != 1 || rendererPackIDs(renderer)[0] != packID {
			var err error
			renderer, err = newRendererForPackIDs(cacheDir, resourcePacksPath, assetsPath, []string{packID}, false)
			if err != nil {
				return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to initialize %s renderer: %v", packID, err)
			}
		}

		packRendered, err := warmMissingSkyBlockTexturesWithRendererResult(ctx, renderer, []string{packID}, itemIDs, options)
		if err != nil {
			return nil, err
		}
		maps.Copy(rendered, packRendered)
		packRendersReady(packID)
	}
	return rendered, nil
}

func warmMissingSkyBlockTexturesWithRendererResult(ctx context.Context, renderer *mr.Renderer, packIDs []string, itemIDs []string, options mr.PreRenderOptions) (map[string]struct{}, error) {
	rendered := map[string]struct{}{}
	if ctx == nil {
		ctx = context.Background()
	}
	if renderer == nil {
		return nil, fmt.Errorf("[CUSTOM_RESOURCES] renderer is not initialized")
	}
	packSignature := packSignatureFromPackIDs(packIDs)

	if options.Workers <= 0 {
		// Half the cores: requests are served at the same time.
		options.Workers = max(runtime.GOMAXPROCS(0)/2, 1)
	}

	timeNow := time.Now()
	fmt.Printf("[CUSTOM_RESOURCES] Pre-rendering %s missing SkyBlock items for packs %s with %d workers...\n", utility.AddCommas(len(itemIDs)), packSignature, options.Workers)
	if len(itemIDs) == 0 {
		fmt.Printf("[CUSTOM_RESOURCES] Pre-rendered 0 SkyBlock items for packs %s, skipped 0, failed 0 in %s\n", packSignature, time.Since(timeNow))
		return rendered, nil
	}

	output, err := renderer.PreRenderSkyBlockItemIDs(ctx, itemIDs, options)
	if err != nil {
		return nil, fmt.Errorf("[CUSTOM_RESOURCES] Failed to pre-render SkyBlock items for packs %s: %v", packSignature, err)
	}

	for _, item := range output.Entries {
		if item.Error == "" && !item.Skipped {
			if strings.TrimSpace(item.Path) != "" {
				rendered[filepath.Base(item.Path)] = struct{}{}
			}
			setCachedTextureForStableKey(packSignature, "skyblock:"+item.InputID, AppliedItemTexture{
				Texture:     publicCacheTextureURL(item.Path),
				TexturePack: item.TexturePackID,
			})
		}
	}

	byModel, err := preRenderByItemModel(ctx, renderer, packIDs, output.Entries, options.Workers)
	if err != nil {
		return nil, err
	}
	succeeded, skipped, failed := output.Succeeded, output.Skipped, output.Failed
	for _, item := range output.Entries {
		path, ok := byModel[item.InputID]
		if !ok {
			continue
		}
		rendered[filepath.Base(path)] = struct{}{}
		noteRenderedTexture(AppliedItemTexture{Texture: publicCacheTextureURL(path)})
		succeeded++
		if item.Error != "" {
			failed--
		} else {
			skipped--
		}
	}

	fmt.Printf("[CUSTOM_RESOURCES] Pre-rendered %d SkyBlock items for packs %s, skipped %d, failed %d in %s\n", succeeded, packSignature, skipped, failed, time.Since(timeNow))
	return rendered, nil
}

// preRenderByItemModel renders the items a pack only knows by their item model, such as DIVAN_DRILL whose model is
// called divans_drill, and returns the files it wrote by SkyBlock ID. Without them the lookup by SkyBlock ID would
// answer with a pack further down the list.
func preRenderByItemModel(ctx context.Context, renderer *mr.Renderer, packIDs []string, entries []mr.PreRenderedItem, workers int) (map[string]string, error) {
	inputs := itemModelInputsToPreRender(entries, packIDs, constants.ItemsSnapshot())
	paths := make([]string, len(inputs))

	g, groupCtx := errgroup.WithContext(ctx)
	g.SetLimit(workers)
	for i, input := range inputs {
		g.Go(func() error {
			if err := groupCtx.Err(); err != nil {
				return err
			}
			rendered, err := renderer.RenderItemNBTWithPackIDs(itemTextureInputRenderMap(input), packIDsForRenderer(packIDs))
			if err != nil || !slices.Contains(packIDs, rendered.TexturePackID) {
				return nil
			}
			paths[i] = rendered.Path
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	pathsByID := make(map[string]string, len(inputs))
	for i, path := range paths {
		if strings.TrimSpace(path) != "" {
			pathsByID[inputs[i].SkyBlockID] = path
		}
	}
	return pathsByID, nil
}

func itemModelInputsToPreRender(entries []mr.PreRenderedItem, packIDs []string, items map[string]models.ProcessedHypixelItem) []ItemTextureInput {
	inputs := make([]ItemTextureInput, 0)
	for _, entry := range entries {
		item, ok := items[entry.InputID]
		if entry.Path != "" || !ok || !strings.Contains(item.ItemModel, ":") || strings.HasPrefix(item.ItemModel, "minecraft:") {
			continue
		}
		input := ItemTextureInput{
			ID:         strings.ToLower(item.Material),
			ItemModel:  item.ItemModel,
			SkyBlockID: item.SkyblockID,
			NumericID:  item.ItemId,
			Damage:     item.Damage,
		}
		if len(rendererPackIDsForInput(input, packIDs)) > 0 {
			inputs = append(inputs, input)
		}
	}
	return inputs
}

func rendererPackIDs(renderer *mr.Renderer) []string {
	if renderer == nil {
		return nil
	}
	return packIDsForRenderer(normalizePackIDs(renderer.PackIDs()))
}
