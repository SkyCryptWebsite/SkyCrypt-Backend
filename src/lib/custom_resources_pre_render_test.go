package lib

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func testPackManifest(edit func(*renderedResourcePackManifest)) renderedResourcePackManifest {
	manifest := renderedResourcePackManifest{
		SchemaVersion:  renderedResourcePackManifestSchemaVersion,
		RendererModule: renderedResourcePackManifestRendererModule,
		ItemIDHash:     "items",
		ItemIDCount:    2,
		Packs: []renderedResourcePackEntry{
			{ID: "HYPIXEL_PLUS", Version: "1", ArchiveHash: "a", RenderedCount: 2},
			{ID: "HYPIXEL_PACK", Version: "1", MetaHash: "b", RenderedCount: 1},
			{ID: vanillaPackID, Version: "1.21.11", ArchiveHash: "c"},
		},
	}
	if edit != nil {
		edit(&manifest)
	}
	return manifest
}

func TestPacksToPreRender(t *testing.T) {
	both := []string{"HYPIXEL_PLUS", "HYPIXEL_PACK"}
	complete := map[string]int{canonicalPackAlias("HYPIXEL_PLUS"): 2, canonicalPackAlias("HYPIXEL_PACK"): 3}
	tests := []struct {
		name    string
		edit    func(*renderedResourcePackManifest) // changes what the last pre-render saved
		missing bool
		counts  map[string]int
		want    []string
	}{
		{name: "nothing changed", counts: complete},
		{name: "no manifest", missing: true, counts: complete, want: both},
		{name: "schema changed", edit: func(m *renderedResourcePackManifest) { m.SchemaVersion-- }, counts: complete, want: both},
		{name: "renderer changed", edit: func(m *renderedResourcePackManifest) { m.RendererModule = "old" }, counts: complete, want: both},
		{name: "vanilla changed", edit: func(m *renderedResourcePackManifest) { m.Packs[2].Version = "1.21.10" }, counts: complete, want: both},
		{name: "one pack changed", edit: func(m *renderedResourcePackManifest) { m.Packs[1].MetaHash = "old" }, counts: complete, want: []string{"HYPIXEL_PACK"}},
		{name: "one pack is new", edit: func(m *renderedResourcePackManifest) { m.Packs = m.Packs[1:] }, counts: complete, want: []string{"HYPIXEL_PLUS"}},
		{name: "pack order changed", edit: func(m *renderedResourcePackManifest) { slices.Reverse(m.Packs) }, counts: complete},
		{name: "renders of one pack are missing", counts: map[string]int{canonicalPackAlias("HYPIXEL_PLUS"): 1, canonicalPackAlias("HYPIXEL_PACK"): 1}, want: []string{"HYPIXEL_PLUS"}},
		{name: "new item IDs render lazily", edit: func(m *renderedResourcePackManifest) { m.ItemIDHash = "old" }, counts: complete},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The current manifest has no counts: they are only known after a pre-render.
			current := testPackManifest(func(m *renderedResourcePackManifest) {
				for i := range m.Packs {
					m.Packs[i].RenderedCount = 0
				}
			})
			saved := testPackManifest(tt.edit)
			savedManifest := &saved
			if tt.missing {
				savedManifest = nil
			}

			got, reason := packsToPreRender(current, savedManifest, tt.counts)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("packsToPreRender() = %v (%s), want %v", got, reason, tt.want)
			}
			if reason == "" {
				t.Fatal("packsToPreRender() gave no reason")
			}
		})
	}
}

func TestPacksWithoutRenders(t *testing.T) {
	saved := testPackManifest(nil)
	packs := []string{"HYPIXEL_PLUS", "HYPIXEL_PACK", "NEW_PACK"}
	counts := map[string]int{canonicalPackAlias("HYPIXEL_PLUS"): 1, canonicalPackAlias("HYPIXEL_PACK"): 1, canonicalPackAlias("NEW_PACK"): 5}

	if got, want := packsWithoutRenders(packs, &saved, counts), []string{"HYPIXEL_PLUS", "NEW_PACK"}; !slices.Equal(got, want) {
		t.Fatalf("packsWithoutRenders() = %v, want %v", got, want)
	}
	if got := packsWithoutRenders(packs, nil, counts); !slices.Equal(got, packs) {
		t.Fatalf("packsWithoutRenders() without a manifest = %v, want every pack", got)
	}
}

func TestCacheLookupWaitsForPacksBeingPreRendered(t *testing.T) {
	withRenderItemGlobals(t)
	t.Cleanup(func() { setPacksAwaitingRenders(nil) })
	setCachedTextureForStableKey("HYPIXEL_PACK", "skyblock:HYPERION", AppliedItemTexture{
		Texture:     "/cache/rendered/skyblock=HYPERION__pack=HYPIXEL_PACK__hash=A.webp",
		TexturePack: "HYPIXEL_PACK",
	})
	higherFirst := NewTextureApplyContext([]string{"HYPIXEL_PLUS", "HYPIXEL_PACK"})
	lowerFirst := NewTextureApplyContext([]string{"HYPIXEL_PACK", "HYPIXEL_PLUS"})

	setPacksAwaitingRenders([]string{"HYPIXEL_PLUS"})
	if texture, ok := cachedItemTexture("HYPERION", higherFirst); ok {
		t.Fatalf("lookup answered with %s while the pack above it has no renders yet", texture.TexturePack)
	}
	if _, ok := cachedItemTexture("HYPERION", lowerFirst); !ok {
		t.Fatal("lookup missed a render of the first pack")
	}

	packRendersReady("HYPIXEL_PLUS")
	if texture, ok := cachedItemTexture("HYPERION", higherFirst); !ok || texture.TexturePack != "HYPIXEL_PACK" {
		t.Fatalf("lookup after the pre-render = %+v, %v; want the HYPIXEL_PACK render", texture, ok)
	}
}

func TestReplacedRendersLeaveTheIndexButStayOnDisk(t *testing.T) {
	withRenderItemGlobals(t)
	t.Cleanup(func() { replacedRenders.Store(nil) })
	cacheDir := t.TempDir()
	renderedDir := filepath.Join(cacheDir, "rendered")
	if err := os.MkdirAll(renderedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The replaced render sorts last, so indexing it would win over the new one.
	const newRender = "skyblock=HYPERION__pack=HYPIXEL_PACK__hash=A.webp"
	const oldRender = "skyblock=HYPERION__pack=HYPIXEL_PACK__hash=B.webp"
	for _, name := range []string{newRender, oldRender} {
		if err := os.WriteFile(filepath.Join(renderedDir, name), []byte("webp"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	setReplacedRenders([]string{oldRender})
	if loaded, err := reloadRenderedTextureIndex(cacheDir); err != nil || loaded != 1 {
		t.Fatalf("reloadRenderedTextureIndex() = %d, %v; want 1 render", loaded, err)
	}
	noteRenderedTexture(AppliedItemTexture{Texture: "/cache/rendered/" + oldRender, TexturePack: "HYPIXEL_PACK"})
	texture, ok := cachedItemTexture("HYPERION", NewTextureApplyContext([]string{"HYPIXEL_PACK"}))
	if !ok || filepath.Base(texture.Texture) != newRender {
		t.Fatalf("lookup = %q, %v; want %q", texture.Texture, ok, newRender)
	}
	if _, err := os.Stat(filepath.Join(renderedDir, oldRender)); err != nil {
		t.Fatalf("the replaced render is gone while pages can still point at it: %v", err)
	}
}

func TestRemoveRenderedFilesStaysInTheRenderedDirectory(t *testing.T) {
	cacheDir := t.TempDir()
	renderedDir := filepath.Join(cacheDir, "rendered")
	if err := os.MkdirAll(renderedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(cacheDir, "outside.webp")
	render := filepath.Join(renderedDir, "skyblock=A__pack=FSR.webp")
	manifest := filepath.Join(renderedDir, renderedResourcePackManifestFileName)
	for _, path := range []string{outside, render, manifest} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := removeRenderedFiles(renderedDir, []string{"../outside.webp", filepath.Base(render), filepath.Base(manifest), "gone.webp"}); err != nil {
		t.Fatalf("removeRenderedFiles() = %v", err)
	}
	if _, err := os.Stat(render); !os.IsNotExist(err) {
		t.Fatalf("%s was not removed: %v", render, err)
	}
	for _, path := range []string{outside, manifest} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed", path)
		}
	}
}
