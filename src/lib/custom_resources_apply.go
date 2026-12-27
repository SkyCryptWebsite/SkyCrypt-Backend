package lib

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	mr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer"
	mbr "github.com/SkyCryptWebsite/SkyCrypt-Assets-Renderer/src/MinecraftBlockRenderer"
	skycrypttypes "github.com/SkyCryptWebsite/SkyCrypt-Types"

	"skycrypt/src/constants"
	"skycrypt/src/utility"
)

var customModelSupportCache = struct {
	sync.RWMutex
	values map[string]bool
}{values: make(map[string]bool)}

var resourcePackModelIndex = struct {
	sync.RWMutex
	buildMu sync.Mutex
	root    string
	models  map[string]map[string]struct{}
}{}

var buildResourcePackModelIndexFunc = buildResourcePackModelIndex

func stableTextureKeysFromInput(input ItemTextureInput) []string {
	keys := make([]string, 0, 4)
	if skullKey := skullIdentityFromInput(input); skullKey != "" {
		if skyblockID := strings.TrimSpace(input.SkyBlockID); skyblockID != "" {
			keys = append(keys, "skyblock:"+skyblockID+"|"+skullKey)
		}
		keys = append(keys, skullKey)
		return keys
	}

	itemModel := normalizeMinecraftItemID(input.ItemModel)
	if skyblockID := strings.TrimSpace(input.SkyBlockID); skyblockID != "" {
		if itemModel != "" {
			keys = append(keys, "skyblock:"+skyblockID+"|itemmodel:"+itemModel)
		} else {
			keys = append(keys, "skyblock:"+skyblockID)
		}
		return keys
	}
	if itemModel != "" {
		keys = append(keys, "itemmodel:"+itemModel)
	}
	if id := normalizeMinecraftItemID(input.ID); id != "" {
		keys = append(keys, fmt.Sprintf("mc:%s|damage:%d|color:%d", id, input.Damage, input.DisplayColor))
	}
	if skinHash := skullTextureHashFromOwner(input.SkullOwner); skinHash != "" {
		keys = append(keys, "skull:"+skinHash)
	}
	return keys
}

func isGenericPackedSkullTexture(input ItemTextureInput, texture AppliedItemTexture) bool {
	id := normalizeMinecraftItemID(input.ID)
	if id == "" {
		id = normalizeMinecraftItemID(input.ItemModel)
	}
	hasSkullIdentity := skullIdentityFromInput(input) != ""
	if !hasSkullIdentity && !isVanillaSkullItemID(id) {
		return false
	}

	texturePath := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(texture.Texture), "\\", "/"))
	if hasSkullIdentity && (sameTexturePack(texture.TexturePack, "vanilla") || strings.Contains(texturePath, "pack=vanilla")) {
		return true
	}

	return strings.Contains(texturePath, "model=minecraft_item_template_skull") &&
		strings.Contains(texturePath, "tex1=block_soul_sand")
}

func isVanillaSkullItemID(id string) bool {
	switch normalizeMinecraftItemID(id) {
	case "minecraft:player_head",
		"minecraft:zombie_head",
		"minecraft:skeleton_skull",
		"minecraft:wither_skeleton_skull",
		"minecraft:creeper_head",
		"minecraft:dragon_head",
		"minecraft:piglin_head":
		return true
	default:
		return false
	}
}

func cachedTextureForInputDetailed(input ItemTextureInput, textureCtx TextureApplyContext) (AppliedItemTexture, bool, string) {
	skyblockID := strings.TrimSpace(input.SkyBlockID)
	hasItemModel := normalizeMinecraftItemID(input.ItemModel) != ""
	hasSkullIdentity := skullIdentityFromInput(input) != ""
	if !hasItemModel || hasSkullIdentity {
		if texture, ok := cachedStableSkyBlockTexture(skyblockID, textureCtx); ok && !isGenericPackedSkullTexture(input, texture) {
			return texture, true, "stable_skyblock_cache"
		}
	}

	for _, stableKey := range stableTextureKeysFromInput(input) {
		if skyblockID != "" && stableKey == "skyblock:"+skyblockID {
			continue
		}
		if texture, ok := cachedTextureForStableKey(stableKey, textureCtx.PackSignature, textureCtx.EnabledPackIDs, textureCtx.EnabledPackSet); ok && !isGenericPackedSkullTexture(input, texture) {
			return texture, true, "stable_key_cache"
		}
	}
	if skyblockID != "" && !hasSkullIdentity && !hasItemModel {
		if texture, ok := cachedItemTexture(skyblockID, textureCtx); ok && !isGenericPackedSkullTexture(input, texture) {
			return texture, true, "legacy_skyblock_cache"
		}
	}
	return AppliedItemTexture{}, false, ""
}

func cachedStableSkyBlockTexture(skyblockID string, textureCtx TextureApplyContext) (AppliedItemTexture, bool) {
	if skyblockID == "" {
		return AppliedItemTexture{}, false
	}
	return cachedTextureForStableKey("skyblock:"+skyblockID, textureCtx.PackSignature, textureCtx.EnabledPackIDs, textureCtx.EnabledPackSet)
}

func itemTextureInputRenderMap(input ItemTextureInput) map[string]any {
	id := normalizeMinecraftItemID(input.ID)
	if id == "" && input.NumericID > 0 {
		if mapped := mbr.GetVanillaItemId(mbr.ItemModel{NumericId: input.NumericID, ItemDamage: input.Damage}); mapped != "" {
			id = "minecraft:" + mapped
		}
	}
	if id == "" && input.ItemModel != "" {
		id = normalizeMinecraftItemID(input.ItemModel)
	}

	tag := input.Tag
	if tag == nil {
		tag = map[string]any{"ExtraAttributes": map[string]any{"id": input.SkyBlockID}}
	}

	itemMap := map[string]any{
		"id":          id,
		"tag":         tag,
		"damage":      input.Damage,
		"item_id":     input.NumericID,
		"skyblock_id": input.SkyBlockID,
	}
	if input.ItemModel != "" {
		itemMap["ItemModel"] = input.ItemModel
	}
	if input.Texture != "" {
		itemMap["texture"] = input.Texture
	}
	return itemMap
}

func itemTextureInputFromMap(itemMap map[string]any) ItemTextureInput {
	itemModel := itemModelFromItem(itemMap)
	id := explicitMinecraftItemIDFromItem(itemMap)
	numericID, _ := textureInt(itemMap, "item_id", "itemId", "itemID")
	damage, _ := textureInt(itemMap, "item_damage", "itemDamage", "damage", "Damage")
	displayColor := 0
	if armorColor := textureString(itemMap, "armor_color", "armorColor"); armorColor != "" {
		if parsed, err := strconv.ParseInt(strings.TrimPrefix(armorColor, "#"), 16, 32); err == nil {
			displayColor = int(parsed)
		}
	} else if color, ok := textureInt(itemMap, "display_color", "displayColor"); ok {
		displayColor = color
	} else if colorHex := displayColorFromItem(itemMap); colorHex != "" {
		if parsed, err := strconv.ParseInt(colorHex, 16, 32); err == nil {
			displayColor = int(parsed)
		}
	}
	tag, _ := textureValue(itemMap, "tag", "Tag")

	return ItemTextureInput{
		ID:           id,
		ItemModel:    itemModel,
		SkyBlockID:   skyblockIDFromItem(itemMap),
		NumericID:    numericID,
		Damage:       damage,
		Texture:      textureString(itemMap, "texture", "Texture"),
		DisplayColor: displayColor,
		Tag:          tag,
	}
}

func skullIdentityFromInput(input ItemTextureInput) string {
	if input.SkullOwner != nil {
		if id := strings.TrimSpace(input.SkullOwner.ID); id != "" {
			return "skullid:" + id
		}
		if skinHash := skullTextureHashFromOwner(input.SkullOwner); skinHash != "" {
			return "skull:" + skinHash
		}
	}

	switch tag := input.Tag.(type) {
	case *skycrypttypes.Tag:
		if tag == nil || tag.SkullOwner == nil {
			return ""
		}
		if id := strings.TrimSpace(tag.SkullOwner.ID); id != "" {
			return "skullid:" + id
		}
		if skinHash := skullTextureHashFromOwner(tag.SkullOwner); skinHash != "" {
			return "skull:" + skinHash
		}
		return ""
	case skycrypttypes.Tag:
		if tag.SkullOwner == nil {
			return ""
		}
		if id := strings.TrimSpace(tag.SkullOwner.ID); id != "" {
			return "skullid:" + id
		}
		if skinHash := skullTextureHashFromOwner(tag.SkullOwner); skinHash != "" {
			return "skull:" + skinHash
		}
		return ""
	case skycrypttypes.TextureItemExtraAttributes:
		if tag.SkullOwner == nil {
			return ""
		}
		if id := strings.TrimSpace(tag.SkullOwner.ID); id != "" {
			return "skullid:" + id
		}
		if skinHash := skullTextureHashFromOwner(tag.SkullOwner); skinHash != "" {
			return "skull:" + skinHash
		}
		return ""
	case *skycrypttypes.TextureItemExtraAttributes:
		if tag == nil || tag.SkullOwner == nil {
			return ""
		}
		if id := strings.TrimSpace(tag.SkullOwner.ID); id != "" {
			return "skullid:" + id
		}
		if skinHash := skullTextureHashFromOwner(tag.SkullOwner); skinHash != "" {
			return "skull:" + skinHash
		}
		return ""
	}

	if _, ok := input.Tag.(map[string]any); ok {
		if tagID := skullOwnerIDFromTag(input.Tag); tagID != "" {
			return "skullid:" + tagID
		}
		if skinHash := skullTextureHashFromTag(input.Tag); skinHash != "" {
			return "skull:" + skinHash
		}
	}
	return ""
}

func skullTextureHashFromOwner(skullOwner *skycrypttypes.SkullOwner) string {
	if skullOwner == nil || len(skullOwner.Properties.Textures) == 0 {
		return ""
	}
	return utility.GetSkinHash(skullOwner.Properties.Textures[0].Value)
}

func skullFallbackTexture(input ItemTextureInput) AppliedItemTexture {
	if texture := headTextureURL(input.Texture); texture.Texture != "" {
		return texture
	}
	if skinHash := skullTextureHashFromOwner(input.SkullOwner); skinHash != "" {
		return AppliedItemTexture{Texture: fmt.Sprintf("%s/api/head/%s", utility.GetDomain(), skinHash)}
	}
	if skinHash := skullTextureHashFromTag(input.Tag); skinHash != "" {
		return AppliedItemTexture{Texture: fmt.Sprintf("%s/api/head/%s", utility.GetDomain(), skinHash)}
	}
	return AppliedItemTexture{}
}

func rendererPackIDsForInput(input ItemTextureInput, enabledPackIDs []string) []string {
	model := normalizeMinecraftItemID(input.ItemModel)
	if model == "" || strings.HasPrefix(model, "minecraft:") {
		return enabledPackIDs
	}

	supported := make([]string, 0, len(enabledPackIDs))
	for _, packID := range enabledPackIDs {
		if resourcePackContainsModel(packID, model) {
			supported = append(supported, packID)
		}
	}
	return supported
}

func resourcePackContainsModel(packID string, model string) bool {
	key := strings.ToLower(strings.TrimSpace(packID) + "|" + model)
	customModelSupportCache.RLock()
	if supported, ok := customModelSupportCache.values[key]; ok {
		customModelSupportCache.RUnlock()
		return supported
	}
	customModelSupportCache.RUnlock()

	supported := resourcePackContainsModelUncached(packID, model)
	customModelSupportCache.Lock()
	customModelSupportCache.values[key] = supported
	customModelSupportCache.Unlock()
	return supported
}

func resourcePackContainsModelUncached(packID string, model string) bool {
	appRoot, err := appRootDir()
	if err != nil {
		return false
	}
	resourcePacksPath := filepath.Join(appRoot, "assets", "resourcepacks")
	modelPath := resourcePackModelPath(model)
	if modelPath == "" {
		return false
	}
	if err := ensureResourcePackModelIndex(resourcePacksPath); err != nil {
		return false
	}

	resourcePackModelIndex.RLock()
	models := resourcePackModelIndex.models[strings.ToLower(strings.TrimSpace(packID))]
	_, supported := models[modelPath]
	if !supported {
		_, supported = models[filepath.Base(modelPath)]
	}
	resourcePackModelIndex.RUnlock()
	return supported
}

func resourcePackModelPath(model string) string {
	modelParts := strings.SplitN(strings.TrimSpace(model), ":", 2)
	if len(modelParts) != 2 || strings.TrimSpace(modelParts[0]) == "" || strings.TrimSpace(modelParts[1]) == "" {
		return ""
	}
	return strings.ToLower(filepath.ToSlash(filepath.Join("assets", modelParts[0], "models", modelParts[1]+".json")))
}

func ensureResourcePackModelIndex(resourcePacksPath string) error {
	resourcePackModelIndex.RLock()
	ready := resourcePackModelIndex.root == resourcePacksPath && resourcePackModelIndex.models != nil
	resourcePackModelIndex.RUnlock()
	if ready {
		return nil
	}

	resourcePackModelIndex.buildMu.Lock()
	defer resourcePackModelIndex.buildMu.Unlock()

	resourcePackModelIndex.RLock()
	ready = resourcePackModelIndex.root == resourcePacksPath && resourcePackModelIndex.models != nil
	resourcePackModelIndex.RUnlock()
	if ready {
		return nil
	}

	models, err := buildResourcePackModelIndexFunc(resourcePacksPath)
	if err != nil {
		return err
	}
	resourcePackModelIndex.Lock()
	if resourcePackModelIndex.root != resourcePacksPath || resourcePackModelIndex.models == nil {
		resourcePackModelIndex.root = resourcePacksPath
		resourcePackModelIndex.models = models
	}
	resourcePackModelIndex.Unlock()
	return nil
}

func buildResourcePackModelIndex(resourcePacksPath string) (map[string]map[string]struct{}, error) {
	entries, err := os.ReadDir(resourcePacksPath)
	if err != nil {
		return nil, err
	}
	indexed := make(map[string]map[string]struct{})
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		packDir := filepath.Join(resourcePacksPath, entry.Name())
		metaFile, err := os.Open(filepath.Join(packDir, "meta.json"))
		if err != nil {
			continue
		}
		var meta resourcePackMeta
		decodeErr := json.NewDecoder(metaFile).Decode(&meta)
		_ = metaFile.Close()
		packID := strings.ToLower(strings.TrimSpace(meta.ID))
		if decodeErr != nil || packID == "" {
			continue
		}
		packModels := make(map[string]struct{})
		if err := indexResourcePackDirectory(packDir, packModels); err != nil {
			continue
		}
		if err := indexResourcePackArchives(packDir, packModels); err != nil {
			continue
		}
		indexed[packID] = packModels
	}
	return indexed, nil
}

func indexResourcePackDirectory(packDir string, models map[string]struct{}) error {
	return filepath.WalkDir(packDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(packDir, path)
		if err != nil {
			return err
		}
		normalized := strings.ToLower(filepath.ToSlash(relative))
		if modelPath := packModelPath(normalized); modelPath != "" {
			models[modelPath] = struct{}{}
		}
		return nil
	})
}

func indexResourcePackArchives(packDir string, models map[string]struct{}) error {
	files, err := os.ReadDir(packDir)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.IsDir() || !strings.EqualFold(filepath.Ext(file.Name()), ".zip") {
			continue
		}
		archive, err := zip.OpenReader(filepath.Join(packDir, file.Name()))
		if err != nil {
			continue
		}
		for _, archiveFile := range archive.File {
			archivePath := strings.ToLower(filepath.ToSlash(archiveFile.Name))
			if modelPath := packModelPath(archivePath); modelPath != "" {
				models[modelPath] = struct{}{}
			}
			if archivePath != "pack.cats" {
				continue
			}
			reader, err := archiveFile.Open()
			if err != nil {
				continue
			}
			data, readErr := io.ReadAll(reader)
			_ = reader.Close()
			if readErr != nil {
				continue
			}
			for modelPath := range extractResourcePackModelPaths(data) {
				models[modelPath] = struct{}{}
			}
		}
		_ = archive.Close()
	}
	return nil
}

// packModelPath returns the model a file in a pack provides, or "" for other files. Packs may keep files in
// overlay directories (legacy/assets/...), and an item definition alone is enough: it can point at a vanilla model.
func packModelPath(packPath string) string {
	index := strings.Index(packPath, "assets/")
	if index < 0 || (index > 0 && packPath[index-1] != '/') || !strings.HasSuffix(packPath, ".json") {
		return ""
	}
	parts := strings.SplitN(packPath[index:], "/", 4)
	if len(parts) != 4 || (parts[2] != "models" && parts[2] != "items") {
		return ""
	}
	return strings.Join([]string{"assets", parts[1], "models", parts[3]}, "/")
}

func extractResourcePackModelPaths(data []byte) map[string]struct{} {
	paths := make(map[string]struct{})
	content := strings.ToLower(filepath.ToSlash(string(data)))
	for searchFrom := 0; searchFrom < len(content); {
		start := strings.Index(content[searchFrom:], "assets/")
		if start < 0 {
			break
		}
		start += searchFrom
		end := start
		for end < len(content) {
			isDelimiter := false
			switch content[end] {
			case 0, '\n', '\r', '\t', ' ', '"', '\'', ',', ':', ';', '}', ']', ')':
				isDelimiter = true
			}
			if isDelimiter {
				break
			}
			end++
		}
		candidate := content[start:end]
		if strings.HasSuffix(candidate, ".json") {
			paths[candidate] = struct{}{}
			paths[filepath.Base(candidate)] = struct{}{}
		}
		searchFrom = start + len("assets/")
	}
	for searchFrom := 0; searchFrom < len(content); {
		suffixOffset := strings.Index(content[searchFrom:], ".json")
		if suffixOffset < 0 {
			break
		}
		suffixOffset += searchFrom
		end := suffixOffset + len(".json")
		start := suffixOffset
		for start > 0 && isResourcePackFilenameByte(content[start-1]) {
			start--
		}
		candidate := content[start:end]
		if strings.Contains(candidate, "/models/") || strings.Contains(candidate, "_") {
			paths[candidate] = struct{}{}
			paths[filepath.Base(candidate)] = struct{}{}
		}
		searchFrom = end
	}
	return paths
}

func isResourcePackFilenameByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '/' || value == '_' || value == '-' || value == '.'
}

func textureDebugTraceEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("ITEM_PROCESSING_DEBUG")), "trace")
}

func recordTextureDecision(input ItemTextureInput, texture AppliedItemTexture, reason string, duration time.Duration) {
	if !textureDebugTraceEnabled() {
		return
	}
	fmt.Printf(
		"[TEXTURE_DEBUG] reason=%s skyblock_id=%q minecraft_id=%q item_model=%q texture_pack=%q duration=%s texture=%q\n",
		reason,
		strings.TrimSpace(input.SkyBlockID),
		normalizeMinecraftItemID(input.ID),
		normalizeMinecraftItemID(input.ItemModel),
		texture.TexturePack,
		duration,
		texture.Texture,
	)
}

func skullOwnerIDFromTag(tag any) string {
	if tag == nil {
		return ""
	}
	tagMap, ok := tag.(map[string]any)
	if !ok {
		normalized, ok := normalizeTextureItem(tag)
		if !ok {
			return ""
		}
		tagMap = normalized
	}
	skullOwner, ok := textureMap(tagMap, "SkullOwner", "skullOwner", "skull_owner")
	if !ok {
		return ""
	}
	return textureString(skullOwner, "Id", "ID", "id")
}

func skullTextureHashFromTag(tag any) string {
	if tag == nil {
		return ""
	}
	tagMap, ok := tag.(map[string]any)
	if !ok {
		normalized, ok := normalizeTextureItem(tag)
		if !ok {
			return ""
		}
		tagMap = normalized
	}
	return skullTextureHashFromValues(tagMap)
}

func ApplyTextureInput(input ItemTextureInput, textureCtx TextureApplyContext) AppliedItemTexture {
	timeNow := time.Now()
	stats := textureCtx.Stats
	stats.Total++

	finish := func(reason string, texture AppliedItemTexture) AppliedItemTexture {
		recordTextureDecision(input, texture, reason, time.Since(timeNow))
		return texture
	}

	if cachedTexture, ok, reason := cachedTextureForInputDetailed(input, textureCtx); ok {
		stats.CacheHits++
		return finish("cache_hit:"+reason, cachedTexture)
	}
	stats.CacheMisses++

	skullFallback := skullFallbackTexture(input)
	id := normalizeMinecraftItemID(input.ID)
	if id == "" && input.ItemModel != "" {
		id = normalizeMinecraftItemID(input.ItemModel)
	}
	isGenericSkullInput := skullFallback.Texture != "" && strings.TrimSpace(input.SkyBlockID) == "" && id == "minecraft:player_head"

	canRuntimeRender := !isGenericSkullInput && !textureCtx.DisableRuntimeRender
	if canRuntimeRender && renderInMaster() {
		// A prefork child never builds a renderer: the master renders queued items, and the result is read here
		// once it is ready. Until then the item gets its fallback texture, cached only briefly.
		if texture, reason, ok := queuedRuntimeRender(input, textureCtx); ok {
			noteRenderedTexture(texture)
			return finish(reason, texture)
		}
	} else if canRuntimeRender {
		renderer := currentCustomResourceRenderer()
		if renderer == nil {
			stats.RuntimeRenderSkipped++
		} else if texture, reason, ok := runtimeRenderTexture(renderer, input, textureCtx, stats); ok {
			noteRenderedTexture(texture)
			return finish(reason, texture)
		}
	} else {
		stats.RuntimeRenderSkipped++
	}

	if skullFallback.Texture != "" {
		return finish("skull_head_fallback", skullFallback)
	}

	if input.NumericID >= 298 && input.NumericID <= 301 {
		armorType := constants.ARMOR_TYPES[input.NumericID-298]
		armorColor := ""
		if input.DisplayColor != 0 {
			armorColor = fmt.Sprintf("%06X", input.DisplayColor)
		}
		if armorColor == "" && input.SkyBlockID != "" {
			if item, ok := constants.GetItem(input.SkyBlockID); ok && item.Color != "" {
				armorColor = item.Color
			}
		}
		if armorColor == "" {
			armorColor = "A06540"
		}
		return finish("leather_fallback", AppliedItemTexture{Texture: fmt.Sprintf("%s/api/leather/%s/%s", utility.GetDomain(), armorType, armorColor)})
	}

	if input.NumericID > 0 && shouldUseLegacyNumericFallback(id) {
		textureID := mbr.GetVanillaItemId(mbr.ItemModel{
			NumericId:  input.NumericID,
			ItemDamage: input.Damage,
		})
		if textureID != "" && "minecraft:"+textureID != id {
			input.ID = "minecraft:" + textureID
			input.NumericID = 0
			texture := ApplyTextureInput(input, textureCtx)
			return finish("numeric_fallback", texture)
		}
	}

	if vanillaTexture := vanillaTextureURL(id); vanillaTexture.Texture != "" {
		return finish("vanilla_texture_fallback", vanillaTexture)
	}
	if vanillaTexture := vanillaSpecialHeadTextureURL(id); vanillaTexture.Texture != "" {
		return finish("vanilla_special_head_fallback", vanillaTexture)
	}
	if vanillaTexture := vanillaModelTextureURL(id); vanillaTexture.Texture != "" {
		return finish("vanilla_model_fallback", vanillaTexture)
	}

	fmt.Printf("[CUSTOM_RESOURCES] No texture found for item id=%q skyblock_id=%q item_id=%d damage=%d\n", id, input.SkyBlockID, input.NumericID, input.Damage)
	return finish("barrier_fallback", AppliedItemTexture{Texture: barrierTextureURL()})
}

func ApplyTexture(item any, enabledPacksParam ...[]string) AppliedItemTexture {
	timeNow := time.Now()
	textureCtx := NewTextureApplyContext(enabledPacksParam...)
	if itemMap, ok := item.(map[string]any); ok {
		input := itemTextureInputFromMap(itemMap)
		if skullIdentityFromInput(input) == "" {
			if cachedTexture, ok := cachedTextureFromRawMap(itemMap, textureCtx); ok {
				recordTextureDecision(input, cachedTexture, "cache_hit:raw_map_cache", time.Since(timeNow))
				return cachedTexture
			}
		}
		if cachedTexture, ok, reason := cachedTextureForInputDetailed(input, textureCtx); ok {
			recordTextureDecision(input, cachedTexture, "cache_hit:"+reason, time.Since(timeNow))
			return cachedTexture
		}
		return ApplyTextureInput(input, textureCtx)
	}

	itemMap, ok := normalizeTextureItem(item)
	if !ok {
		return AppliedItemTexture{Texture: barrierTextureURL()}
	}
	return ApplyTextureInput(itemTextureInputFromMap(itemMap), textureCtx)
}

// runtimeRenderTexture renders input with the stack it should use, and retries a failed render as the plain vanilla
// item. ok is false when neither gave a usable texture.
func runtimeRenderTexture(renderer *mr.Renderer, input ItemTextureInput, textureCtx TextureApplyContext, stats *TextureApplyStats) (AppliedItemTexture, string, bool) {
	id := normalizeMinecraftItemID(input.ID)
	if id == "" && input.ItemModel != "" {
		id = normalizeMinecraftItemID(input.ItemModel)
	}
	itemMap := map[string]any(nil)
	var renderErr error
	renderPackIDs := rendererPackIDsForInput(input, textureCtx.EnabledPackIDs)
	{
		itemMap = itemTextureInputRenderMap(input)
		customTexture, err := renderer.RenderItemNBTWithPackIDs(itemMap, packIDsForRenderer(renderPackIDs))
		if stats != nil {
			stats.RenderAttempts++
		}
		if err != nil {
			renderErr = err
		}
		if customTexture != nil && customTexture.Path != "" && texturePackEnabled(customTexture.TexturePackID, textureCtx.EnabledPackSet) {
			outputTexture := AppliedItemTexture{
				Texture:     publicCacheTextureURL(customTexture.Path),
				TexturePack: customTexture.TexturePackID,
			}
			if !isGenericPackedSkullTexture(input, outputTexture) {
				return outputTexture, "runtime_render_hit", true
			}
		}

		if renderErr != nil && id != "" && vanillaItemResourceExists(id) {
			if vanillaItem := vanillaRenderItem(itemMap, id); vanillaItem != nil {
				customTexture, err := renderer.RenderItemNBTWithPackIDs(vanillaItem, packIDsForRenderer(renderPackIDs))
				if stats != nil {
					stats.RenderAttempts++
				}
				// The plain item rendering is enough: that the packs have nothing for the SkyBlock item is normal.
				renderErr = err
				if customTexture != nil && customTexture.Path != "" && texturePackEnabled(customTexture.TexturePackID, textureCtx.EnabledPackSet) {
					outputTexture := AppliedItemTexture{
						Texture:     publicCacheTextureURL(customTexture.Path),
						TexturePack: customTexture.TexturePackID,
					}
					if !isGenericPackedSkullTexture(input, outputTexture) {
						return outputTexture, "runtime_vanilla_render_hit", true
					}
				}
			}
		}
	}
	// Without a pack that has the item's model there is nothing to render, and the item gets its fallback.
	if renderErr != nil && len(renderPackIDs) > 0 {
		fmt.Printf("[CUSTOM_RESOURCES] RenderItemNBT failed id=%q skyblock_id=%q error=%v\n", id, input.SkyBlockID, renderErr)
	}
	return AppliedItemTexture{}, "", false
}
