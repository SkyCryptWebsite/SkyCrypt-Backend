package lib

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	notenoughupdates "skycrypt/src/NotEnoughUpdates"
	"skycrypt/src/constants"
	"skycrypt/src/models"
	"skycrypt/src/utility"
)

func preRenderSkyBlockItemIDs() []string {
	skyblockItems := constants.ItemsSnapshot()
	seen := map[string]struct{}{}
	itemIDs := make([]string, 0, len(skyblockItems))

	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		itemIDs = append(itemIDs, id)
	}

	for _, item := range skyblockItems {
		addID(item.SkyblockID)
	}

	if appRoot, err := appRootDir(); err == nil {
		if entries, err := os.ReadDir(filepath.Join(appRoot, "NotEnoughUpdates-REPO", "items")); err == nil {
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}

				name := entry.Name()
				if strings.EqualFold(filepath.Ext(name), ".json") {
					addID(strings.TrimSuffix(name, filepath.Ext(name)))
				}
			}
		}
	}

	notenoughupdates.CACHED_NEU_ITEMS.Range(func(key, value any) bool {
		if keyID, ok := key.(string); ok {
			addID(keyID)
		}

		switch item := value.(type) {
		case models.NEUItem:
			addID(item.NEUId)
			if item.NBT.ExtraAttributes != nil {
				addID(item.NBT.ExtraAttributes.Id)
			}
		case *models.NEUItem:
			if item != nil {
				addID(item.NEUId)
				if item.NBT.ExtraAttributes != nil {
					addID(item.NBT.ExtraAttributes.Id)
				}
			}
		}

		return true
	})

	return itemIDs
}

func renderedResourcePackManifestPath(cacheDir string) string {
	return filepath.Join(cacheDir, "rendered", renderedResourcePackManifestFileName)
}

func buildRenderedResourcePackManifest(resourcePacksPath string, itemIDs []string) (renderedResourcePackManifest, error) {
	packs, err := renderedResourcePackEntries(resourcePacksPath)
	if err != nil {
		return renderedResourcePackManifest{}, err
	}
	itemIDHash, itemIDCount := resourcePackItemIDHash(itemIDs)

	return renderedResourcePackManifest{
		SchemaVersion:  renderedResourcePackManifestSchemaVersion,
		RendererModule: renderedResourcePackManifestRendererModule,
		ItemIDHash:     itemIDHash,
		ItemIDCount:    itemIDCount,
		Packs:          packs,
	}, nil
}

// renderedResourcePackEntries describes the contents of every configured pack, and of vanilla.
func renderedResourcePackEntries(resourcePacksPath string) ([]renderedResourcePackEntry, error) {
	configs, err := loadResourcePackConfigs(resourcePacksPath)
	if err != nil {
		return nil, err
	}
	dirsByPackID, err := resourcePackDirsByCanonicalID(resourcePacksPath)
	if err != nil {
		return nil, err
	}

	packs := make([]renderedResourcePackEntry, 0, len(configs)+1)
	for _, config := range configs {
		id := strings.TrimSpace(config.Id)
		if id == "" {
			continue
		}

		packDirName := dirsByPackID[canonicalPackAlias(id)]
		metaHash := ""
		archiveName := ""
		archiveHash := ""
		if packDirName != "" {
			packDir := filepath.Join(resourcePacksPath, packDirName)
			metaHash, err = optionalFileSHA256(filepath.Join(packDir, "meta.json"))
			if err != nil {
				return nil, err
			}
			archiveName, archiveHash, err = resourcePackArchivesFingerprint(packDir)
			if err != nil {
				return nil, err
			}
		}

		packs = append(packs, renderedResourcePackEntry{
			ID:          id,
			Name:        strings.TrimSpace(config.Name),
			Version:     strings.TrimSpace(config.Version),
			MetaHash:    metaHash,
			ArchiveHash: archiveHash,
			ArchiveName: archiveName,
		})
	}

	vanillaEntry, err := vanillaResourcePackEntry(resourcePacksPath)
	if err != nil {
		return nil, err
	}
	return append(packs, vanillaEntry), nil
}

func resourcePackDirsByCanonicalID(resourcePacksPath string) (map[string]string, error) {
	files, err := os.ReadDir(resourcePacksPath)
	if err != nil {
		return nil, err
	}

	dirs := map[string]string{}
	for _, file := range files {
		if !file.IsDir() {
			continue
		}

		metaPath := filepath.Join(resourcePacksPath, file.Name(), "meta.json")
		metaFile, err := os.Open(metaPath)
		if err != nil {
			continue
		}
		var meta resourcePackMeta
		decodeErr := json.NewDecoder(metaFile).Decode(&meta)
		_ = metaFile.Close()
		if decodeErr != nil {
			continue
		}

		id := strings.TrimSpace(meta.ID)
		if id == "" || strings.EqualFold(id, "vanilla") {
			continue
		}
		dirs[canonicalPackAlias(id)] = file.Name()
	}
	return dirs, nil
}

func vanillaResourcePackEntry(resourcePacksPath string) (renderedResourcePackEntry, error) {
	vanillaDir := filepath.Join(resourcePacksPath, "Vanilla")
	versionPath := filepath.Join(vanillaDir, "version.txt")
	version := ""
	if versionBytes, err := os.ReadFile(versionPath); err == nil {
		version = strings.TrimSpace(string(versionBytes))
	} else if !os.IsNotExist(err) {
		return renderedResourcePackEntry{}, err
	}

	versionHash, err := optionalFileSHA256(versionPath)
	if err != nil {
		return renderedResourcePackEntry{}, err
	}
	archiveName, archiveHash, err := resourcePackArchivesFingerprint(vanillaDir)
	if err != nil {
		return renderedResourcePackEntry{}, err
	}

	return renderedResourcePackEntry{
		ID:          vanillaPackID,
		Name:        "Vanilla",
		Version:     version,
		MetaHash:    versionHash,
		ArchiveHash: archiveHash,
		ArchiveName: archiveName,
	}, nil
}

func resourcePackArchivesFingerprint(packDir string) (string, string, error) {
	files, err := os.ReadDir(packDir)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", nil
		}
		return "", "", err
	}

	archiveNames := make([]string, 0, len(files))
	for _, file := range files {
		if file.IsDir() || !resourcePackArchiveCandidate(file.Name()) {
			continue
		}
		archiveNames = append(archiveNames, file.Name())
	}
	sort.Strings(archiveNames)
	if len(archiveNames) == 0 {
		return "", "", nil
	}

	archiveHashes := make([]string, len(archiveNames))
	for i, archiveName := range archiveNames {
		hash, err := optionalFileSHA256(filepath.Join(packDir, archiveName))
		if err != nil {
			return "", "", err
		}
		archiveHashes[i] = hash
	}
	if len(archiveNames) == 1 {
		return archiveNames[0], archiveHashes[0], nil
	}

	combined := sha256.New()
	for i, archiveName := range archiveNames {
		_, _ = combined.Write([]byte(archiveName))
		_, _ = combined.Write([]byte{0})
		_, _ = combined.Write([]byte(archiveHashes[i]))
		_, _ = combined.Write([]byte{'\n'})
	}
	return strings.Join(archiveNames, ","), hex.EncodeToString(combined.Sum(nil)), nil
}

func resourcePackArchiveCandidate(fileName string) bool {
	lowerName := strings.ToLower(strings.TrimSpace(fileName))
	return strings.HasSuffix(lowerName, ".zip") || strings.HasSuffix(lowerName, ".jar")
}

func optionalFileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	defer func() {
		_ = file.Close()
	}()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func resourcePackItemIDHash(itemIDs []string) (string, int) {
	seen := map[string]struct{}{}
	normalized := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		normalized = append(normalized, id)
	}
	sort.Strings(normalized)

	hash := sha256.New()
	for _, id := range normalized {
		_, _ = hash.Write([]byte(id))
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil)), len(normalized)
}

func readRenderedResourcePackManifest(cacheDir string) (*renderedResourcePackManifest, error) {
	manifestBytes, err := os.ReadFile(renderedResourcePackManifestPath(cacheDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var manifest renderedResourcePackManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

// packsToPreRender returns the packs of current whose renders in cache/rendered are missing or out of date, and why.
// Each pack is rendered on its own on top of vanilla, so a change to one pack leaves the others' renders valid.
// renderedCounts is the number of SkyBlock renders on disk for each canonical pack ID.
func packsToPreRender(current renderedResourcePackManifest, saved *renderedResourcePackManifest, renderedCounts map[string]int) ([]string, string) {
	var allPacks []string
	for _, pack := range current.Packs {
		if pack.ID != vanillaPackID {
			allPacks = append(allPacks, pack.ID)
		}
	}

	if saved == nil {
		return allPacks, "manifest is missing"
	}
	if saved.SchemaVersion != renderedResourcePackManifestSchemaVersion {
		return allPacks, fmt.Sprintf("manifest schema changed from %d to %d", saved.SchemaVersion, renderedResourcePackManifestSchemaVersion)
	}
	if strings.TrimSpace(saved.RendererModule) != renderedResourcePackManifestRendererModule {
		return allPacks, "renderer manifest version changed"
	}

	savedPacks := make(map[string]renderedResourcePackEntry, len(saved.Packs))
	for _, pack := range saved.Packs {
		savedPacks[pack.ID] = pack
	}

	var changed, reasons []string
	for _, pack := range current.Packs {
		savedPack, known := savedPacks[pack.ID]
		renderedCount := savedPack.RenderedCount
		savedPack.RenderedCount = pack.RenderedCount
		if pack.ID == vanillaPackID {
			if savedPack != pack {
				return allPacks, "vanilla assets changed"
			}
			continue
		}

		reason := ""
		if !known {
			reason = "is new"
		} else if savedPack != pack {
			reason = "changed"
		} else if count := renderedCounts[canonicalPackAlias(pack.ID)]; count < renderedCount {
			reason = fmt.Sprintf("has %d rendered textures, manifest expects at least %d", count, renderedCount)
		} else {
			continue
		}
		changed = append(changed, pack.ID)
		reasons = append(reasons, pack.ID+" "+reason)
	}
	if len(changed) > 0 {
		return changed, strings.Join(reasons, ", ")
	}

	if strings.TrimSpace(saved.ItemIDHash) != current.ItemIDHash || saved.ItemIDCount != current.ItemIDCount {
		return nil, "resource packs current; SkyBlock item IDs changed and will render lazily"
	}
	return nil, "manifest current"
}

// packsWithoutRenders returns the packs of toRender that have no complete set of renders from an earlier version to
// serve until the new one is ready.
func packsWithoutRenders(toRender []string, saved *renderedResourcePackManifest, renderedCounts map[string]int) []string {
	savedCounts := map[string]int{}
	if saved != nil {
		for _, pack := range saved.Packs {
			savedCounts[pack.ID] = max(pack.RenderedCount, 1)
		}
	}

	var without []string
	for _, packID := range toRender {
		savedCount, known := savedCounts[packID]
		if !known || renderedCounts[canonicalPackAlias(packID)] < savedCount {
			without = append(without, packID)
		}
	}
	return without
}

// renderedSkyBlockCounts counts the SkyBlock renders in names for each canonical pack ID.
func renderedSkyBlockCounts(names []string) map[string]int {
	counts := map[string]int{}
	for _, name := range names {
		if strings.HasPrefix(name, skyBlockRenderPrefix) {
			counts[canonicalPackAlias(packIDFromRenderedFilename(name))]++
		}
	}
	return counts
}

func forceSkyBlockPreRender() bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv("SKYCRYPT_FORCE_RESOURCEPACK_PRERENDER")))
	return value == "1" || value == "true" || value == "yes"
}

func writeRenderedResourcePackManifest(cacheDir string, manifest renderedResourcePackManifest) error {
	manifestPath := renderedResourcePackManifestPath(cacheDir)
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		return err
	}

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')

	tmpPath := manifestPath + ".tmp"
	if err := os.WriteFile(tmpPath, manifestBytes, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, manifestPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// renderedPackFiles returns the names that are renders of one of packIDs.
func renderedPackFiles(names []string, packIDs []string) []string {
	packs := map[string]struct{}{}
	for _, packID := range packIDs {
		packs[canonicalPackAlias(packID)] = struct{}{}
	}

	var files []string
	for _, name := range names {
		packID := packIDFromRenderedFilename(name)
		if packID == "" {
			continue
		}
		if _, ok := packs[canonicalPackAlias(packID)]; ok {
			files = append(files, name)
		}
	}
	return files
}

// removeRenderedFiles deletes renders by name and returns how many were there.
func removeRenderedFiles(renderedDir string, names []string) (int, error) {
	removed := 0
	for _, name := range names {
		// The names can come from the manifest file.
		if name != filepath.Base(name) || !isRenderedTextureName(name) {
			continue
		}
		if err := os.Remove(filepath.Join(renderedDir, name)); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func renderedOutputPathKey(path string) string {
	return filepath.Clean(strings.TrimSpace(path))
}

func packIDFromRenderedFilename(fileName string) string {
	for _, part := range strings.Split(fileName, "__") {
		if !strings.HasPrefix(part, "pack=") {
			continue
		}
		packID := strings.TrimSpace(strings.TrimPrefix(part, "pack="))
		if ext := filepath.Ext(packID); ext != "" {
			packID = strings.TrimSuffix(packID, ext)
		}
		return packID
	}
	return ""
}

// reloadRenderedTextureIndex replaces the whole index in one step, so lookups never find it empty.
func reloadRenderedTextureIndex(cacheDir string) (int, error) {
	loaded, err := loadRenderedTextureIndex(cacheDir, (*textureCacheBatch).replace)
	if err != nil {
		return 0, err
	}
	recordRenderedTextureIndexDirectoryState(cacheDir)
	return loaded, nil
}

func LoadRenderedTextureIndex(cacheDir string) (int, error) {
	return loadRenderedTextureIndex(cacheDir, func(batch *textureCacheBatch) { batch.apply(true) })
}

func loadRenderedTextureIndex(cacheDir string, store func(*textureCacheBatch)) (int, error) {
	if strings.TrimSpace(cacheDir) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return 0, fmt.Errorf("failed to get current working directory: %v", err)
		}
		cacheDir = filepath.Join(cwd, "cache")
	}
	rememberRenderedTextureIndexCacheDir(cacheDir)
	batch := newTextureCacheBatch()

	renderedDir := filepath.Join(cacheDir, "rendered")
	names, err := readRenderedTextureNames(renderedDir)
	if err != nil {
		store(batch)
		renderedTextureIndexSeen.Lock()
		renderedTextureIndexSeen.names = map[string]struct{}{}
		renderedTextureIndexSeen.Unlock()
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	knownPacks := knownResourcePackAliases()
	loaded := 0
	seen := make(map[string]struct{}, len(names))
	for _, fileName := range names {
		seen[fileName] = struct{}{}
		if indexRenderedTextureFile(batch, renderedDir, fileName, knownPacks) {
			loaded++
		}
	}

	store(batch)
	renderedTextureIndexSeen.Lock()
	renderedTextureIndexSeen.names = seen
	renderedTextureIndexSeen.Unlock()
	return loaded, nil
}

// renderedTextureIndexSeen holds the file names the index was last built from. Rendered files never change once
// written (their names hash what they show), so a refresh only has to index names it hasn't seen.
var renderedTextureIndexSeen = struct {
	sync.Mutex
	names map[string]struct{}
}{names: map[string]struct{}{}}

// refreshRenderedTextureIndex adds renders written since the last load, by this process or another prefork process.
// Reloading the whole index on every refresh re-parsed tens of thousands of names every few seconds in every
// process, about a third of all allocation in production. It falls back to a full reload when files were removed.
func refreshRenderedTextureIndex(cacheDir string) (int, error) {
	renderedDir := filepath.Join(cacheDir, "rendered")
	names, err := readRenderedTextureNames(renderedDir)
	if err != nil {
		return 0, err
	}

	renderedTextureIndexSeen.Lock()
	seenCount := len(renderedTextureIndexSeen.names)
	var added []string
	present := 0
	for _, name := range names {
		if _, ok := renderedTextureIndexSeen.names[name]; ok {
			present++
		} else {
			added = append(added, name)
		}
	}
	renderedTextureIndexSeen.Unlock()

	if present < seenCount {
		// Some files are gone (the cache was cleared or rebuilt): entries may point at them, so start over.
		return LoadRenderedTextureIndex(cacheDir)
	}
	return indexAddedRenderedTextures(renderedDir, added), nil
}

// indexAddedRenderedTextures indexes rendered files that weren't in the index yet and marks them seen.
func indexAddedRenderedTextures(renderedDir string, added []string) int {
	if len(added) == 0 {
		return 0
	}

	batch := newTextureCacheBatch()
	knownPacks := knownResourcePackAliases()
	loaded := 0
	for _, fileName := range added {
		if indexRenderedTextureFile(batch, renderedDir, fileName, knownPacks) {
			loaded++
		}
	}
	// New renders can change what an ordered pack stack resolves to, so its cached answers are dropped as in a
	// full load.
	batch.apply(true)

	renderedTextureIndexSeen.Lock()
	for _, name := range added {
		renderedTextureIndexSeen.names[name] = struct{}{}
	}
	renderedTextureIndexSeen.Unlock()
	return loaded
}

// noteRenderedTexture indexes a runtime render as soon as this process learns of it, whether it rendered the item
// itself or read the prefork master's result from Redis. Before this, new renders only reached the index through
// the directory scan, which listed every file in rendered/ every few seconds in every process: about an eighth of
// all allocation in production.
func noteRenderedTexture(texture AppliedItemTexture) {
	const marker = "/cache/rendered/"
	index := strings.LastIndex(texture.Texture, marker)
	if index < 0 {
		return
	}
	fileName := texture.Texture[index+len(marker):]
	if !isRenderedTextureName(fileName) || strings.Contains(fileName, "/") || isReplacedRender(fileName) {
		return
	}

	renderedTextureIndexSeen.Lock()
	_, seen := renderedTextureIndexSeen.names[fileName]
	renderedTextureIndexSeen.Unlock()
	if seen {
		return
	}

	renderedTextureIndexReloadMu.Lock()
	cacheDir := renderedTextureIndexCacheDir
	renderedTextureIndexReloadMu.Unlock()
	if strings.TrimSpace(cacheDir) == "" {
		return
	}
	// Only files on disk: a seen name that a scan can't find makes it reload the whole index. A Redis result can
	// outlive its file when the cache directory is cleared.
	renderedDir := filepath.Join(cacheDir, "rendered")
	if _, err := os.Stat(filepath.Join(renderedDir, fileName)); err != nil {
		return
	}
	indexAddedRenderedTextures(renderedDir, []string{fileName})
}

// isRenderedTextureName reports whether name is a finished render. The renderer writes through temporary
// ".imagecache-*.webp" files in the same directory; listing one mid-write put it in the seen set, and once it was
// renamed away the next refresh saw a file missing and reloaded the whole index.
func isRenderedTextureName(name string) bool {
	return !strings.HasPrefix(name, ".") && strings.EqualFold(filepath.Ext(name), ".webp")
}

// replacedRenders holds the renders a background pre-render replaced. Pages and caches can still point at them, so they
// stay on disk until the next start, but the index must not pick them up again.
var replacedRenders atomic.Pointer[map[string]struct{}]

func isReplacedRender(name string) bool {
	replaced := replacedRenders.Load()
	if replaced == nil {
		return false
	}
	_, ok := (*replaced)[name]
	return ok
}

func setReplacedRenders(names []string) {
	replaced := make(map[string]struct{}, len(names))
	for _, name := range names {
		replaced[name] = struct{}{}
	}
	replacedRenders.Store(&replaced)
}

// readRenderedTextureNames lists the finished .webp renders in renderedDir, without the replaced ones. Readdirnames skips the per-entry structs and the
// sort os.ReadDir does, which add up for a directory this size.
func readRenderedTextureNames(renderedDir string) ([]string, error) {
	dir, err := os.Open(renderedDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	out := names[:0]
	for _, name := range names {
		if isRenderedTextureName(name) && !isReplacedRender(name) {
			out = append(out, name)
		}
	}
	// Sorted like os.ReadDir, so when two files index the same key the same one wins as before.
	slices.Sort(out)
	return out, nil
}

// indexRenderedTextureFile adds the texture a rendered file stands for to batch, and reports whether it was a
// SkyBlock item render.
func indexRenderedTextureFile(batch *textureCacheBatch, renderedDir string, fileName string, knownPacks map[string]struct{}) bool {
	parts := strings.Split(fileName, "__")
	itemId := ""
	minecraftID := ""
	inputItemModel := ""
	resolvedModel := ""
	texturePack := ""
	packSegments := 0
	modelConflict := false
	for _, part := range parts {
		if strings.HasPrefix(part, "skyblock=") {
			itemId = strings.TrimPrefix(part, "skyblock=")
		} else if strings.HasPrefix(part, "mc=") {
			minecraftID = debugFilenameIdentifier(strings.TrimPrefix(part, "mc="))
		} else if strings.HasPrefix(part, "itemmodel=") {
			modelValue := debugFilenameIdentifier(strings.TrimPrefix(part, "itemmodel="))
			if inputItemModel != "" && modelValue != "" && inputItemModel != modelValue {
				modelConflict = true
			}
			if inputItemModel == "" {
				inputItemModel = modelValue
			}
		} else if strings.HasPrefix(part, "model=") {
			modelValue := debugFilenameIdentifier(strings.TrimPrefix(part, "model="))
			if resolvedModel != "" && modelValue != "" && resolvedModel != modelValue {
				modelConflict = true
			}
			if resolvedModel == "" {
				resolvedModel = modelValue
			}
		} else if strings.HasPrefix(part, "pack=") {
			packSegments++
			texturePack = strings.TrimSpace(strings.TrimPrefix(part, "pack="))
		}
	}
	if modelConflict || packSegments != 1 || !validRenderedTexturePackID(texturePack, knownPacks) {
		return false
	}
	itemModel := inputItemModel
	if itemModel == "" {
		itemModel = resolvedModel
	}

	texture := AppliedItemTexture{
		Texture:     publicCacheTextureURL(filepath.Join(renderedDir, fileName)),
		TexturePack: texturePack,
	}
	if texture.Texture == "" || isStaleVanillaChestParticleRender(texture.Texture) {
		return false
	}
	// A SkyBlock render only stands for that SkyBlock item. Indexing it under the generic itemmodel/mc keys made
	// plain vanilla lookups (GOLDEN_HOE, GHAST_SPAWN_EGG) return whichever SkyBlock item shared the base item.
	if itemId != "" {
		batch.set(texturePack, "skyblock:"+itemId, texture)
		if itemModel != "" {
			batch.set(texturePack, "skyblock:"+itemId+"|itemmodel:"+normalizeMinecraftItemID(itemModel), texture)
		}
		return true
	}
	if itemModel != "" {
		batch.set(texturePack, "itemmodel:"+normalizeMinecraftItemID(itemModel), texture)
	}
	// Likewise an item-model render (itemmodel=hypixel_...__mc=minecraft_golden_hoe) is not the plain base item.
	if minecraftID != "" && inputItemModel == "" {
		batch.set(texturePack, fmt.Sprintf("mc:%s|damage:0|color:0", normalizeMinecraftItemID(minecraftID)), texture)
	}
	return false
}

func validRenderedTexturePackID(packID string, knownPacks map[string]struct{}) bool {
	packID = strings.TrimSpace(packID)
	if packID == "" {
		return false
	}
	if strings.EqualFold(packID, "vanilla") {
		return true
	}
	_, known := knownPacks[canonicalPackAlias(packID)]
	return known
}

func rememberRenderedTextureIndexCacheDir(cacheDir string) {
	cacheDir = strings.TrimSpace(cacheDir)
	if cacheDir == "" {
		return
	}
	renderedTextureIndexReloadMu.Lock()
	renderedTextureIndexCacheDir = cacheDir
	renderedTextureIndexReloadMu.Unlock()
}

func recordRenderedTextureIndexDirectoryState(cacheDir string) {
	cacheDir = strings.TrimSpace(cacheDir)
	modTime := time.Time{}
	if cacheDir != "" {
		if info, err := os.Stat(filepath.Join(cacheDir, "rendered")); err == nil {
			modTime = info.ModTime()
		}
	}

	renderedTextureIndexReloadMu.Lock()
	if cacheDir != "" {
		renderedTextureIndexCacheDir = cacheDir
	}
	renderedTextureIndexLastDirModTime = modTime
	renderedTextureIndexLastLazyReload = time.Now()
	renderedTextureIndexReloadInFlight = false
	renderedTextureIndexReloadMu.Unlock()
}

func scheduleRenderedTextureIndexRefresh() {
	now := time.Now()
	renderedTextureIndexReloadMu.Lock()
	if renderedTextureIndexReloadInFlight ||
		(!renderedTextureIndexLastLazyReload.IsZero() && now.Sub(renderedTextureIndexLastLazyReload) < renderedTextureIndexLazyReloadInterval) {
		renderedTextureIndexReloadMu.Unlock()
		return
	}
	cacheDir := renderedTextureIndexCacheDir
	if strings.TrimSpace(cacheDir) == "" {
		renderedTextureIndexReloadMu.Unlock()
		return
	}
	renderedTextureIndexLastLazyReload = now
	renderedTextureIndexReloadInFlight = true
	renderedTextureIndexReloadMu.Unlock()

	go func() {
		defer func() {
			if recovered := recover(); recovered != nil && (utility.IsVerboseLogging() || strings.EqualFold(os.Getenv("VERBOSE_LOGGING"), "true")) {
				logCustomResourceRoutine("[CUSTOM_RESOURCES] Rendered texture index refresh panicked: %v", recovered)
			}
			renderedTextureIndexReloadMu.Lock()
			renderedTextureIndexReloadInFlight = false
			renderedTextureIndexReloadMu.Unlock()
		}()

		renderedDir := filepath.Join(cacheDir, "rendered")
		info, err := os.Stat(renderedDir)
		if err != nil || !info.IsDir() {
			return
		}
		renderedTextureIndexReloadMu.Lock()
		lastModTime := renderedTextureIndexLastDirModTime
		renderedTextureIndexReloadMu.Unlock()
		if !info.ModTime().After(lastModTime) {
			return
		}

		if _, err := loadRenderedTextureIndexForRefresh(cacheDir); err != nil {
			if utility.IsVerboseLogging() || strings.EqualFold(os.Getenv("VERBOSE_LOGGING"), "true") {
				logCustomResourceRoutine("[CUSTOM_RESOURCES] Failed to refresh rendered texture index: %v", err)
			}
			return
		}

		modTime := info.ModTime()
		if refreshedInfo, err := os.Stat(renderedDir); err == nil {
			modTime = refreshedInfo.ModTime()
		}
		renderedTextureIndexReloadMu.Lock()
		renderedTextureIndexLastDirModTime = modTime
		renderedTextureIndexReloadMu.Unlock()
	}()
}
