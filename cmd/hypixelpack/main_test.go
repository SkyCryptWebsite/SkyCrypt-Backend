package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha1" // #nosec G505 -- the hash Hypixel publishes.
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testMcmeta = `{"pack":{"pack_format":88,"description":"Hypixel SkyBlock"}}`
	itemPath   = "assets/hypixel_skyblock/items/item/sword.json"
)

func packFiles() map[string]string {
	return map[string]string{
		"pack.mcmeta": testMcmeta,
		itemPath:      `{"model":{"type":"minecraft:model","model":"hypixel_skyblock:item/sword"}}`,
		"assets/hypixel_skyblock/models/item/sword.json":  `{}`,
		"assets/hypixel_skyblock/textures/item/sword.png": "png",
		"assets/hypixel_skyblock/sounds/sword.ogg":        "ogg",
	}
}

func zipFiles(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for name, content := range files {
		writer, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data) // #nosec G401 -- the hash Hypixel publishes.
	return hex.EncodeToString(sum[:])
}

// installPack writes an installed pack with one file the new pack no longer has.
func installPack(t *testing.T, hash string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "assets", "resourcepacks", "Hypixel_Pack")
	meta, err := json.Marshal(packMeta{ID: "HYPIXEL_PACK", Name: "Hypixel SkyBlock", Version: "28-11-2026", Hash: hash, Priority: 100})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"meta.json":   string(meta),
		"pack.webp":   "icon",
		"pack.mcmeta": testMcmeta,
		"assets/hypixel_skyblock/items/item/removed.json": `{}`,
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// servePack lists a pack with the given hash and format, and counts its downloads.
func servePack(t *testing.T, archive []byte, hash string, format int) (*httptest.Server, *int) {
	t.Helper()
	downloads := 0
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/packs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"success":true,"packs":[
			{"id":"Ravengard","lastUpdated":1,"versions":[{"packFormat":88,"hash":"other","url":"%[1]s/other.zip"}]},
			{"id":"SkyBlock","lastUpdated":1797633631213,"versions":[
				{"packFormat":97,"hash":"newer","url":"%[1]s/newer.zip"},
				{"packFormat":%[2]d,"hash":"%[3]s","url":"%[1]s/pack.zip"}]}]}`, server.URL, format, hash)
	})
	mux.HandleFunc("/pack.zip", func(w http.ResponseWriter, _ *http.Request) {
		downloads++
		_, _ = w.Write(archive)
	})
	return server, &downloads
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestUpdateInstallsNewPack(t *testing.T) {
	archive := zipFiles(t, packFiles())
	hash := sha1Hex(archive)
	server, downloads := servePack(t, archive, hash, 88)
	dir := installPack(t, "")

	if _, err := update(t.Context(), server.Client(), server.URL+"/packs", dir, 0); err != nil {
		t.Fatal(err)
	}

	var meta packMeta
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(dir, "meta.json"))), &meta); err != nil {
		t.Fatal(err)
	}
	want := packMeta{ID: "HYPIXEL_PACK", Name: "Hypixel SkyBlock", Version: "18-12-2026", Hash: hash, Priority: 100}
	if meta != want {
		t.Fatalf("meta = %+v, want %+v", meta, want)
	}
	if got := readFile(t, filepath.Join(dir, "pack.webp")); got != "icon" {
		t.Fatalf("icon = %q, want it kept", got)
	}
	if got := readFile(t, filepath.Join(dir, itemPath)); got != packFiles()[itemPath] {
		t.Fatalf("item = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "assets/hypixel_skyblock/items/item/removed.json")); !os.IsNotExist(err) {
		t.Fatalf("file the new pack doesn't have is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "assets/hypixel_skyblock/sounds")); !os.IsNotExist(err) {
		t.Fatalf("sounds were unpacked: %v", err)
	}

	if _, err := update(t.Context(), server.Client(), server.URL+"/packs", dir, 0); err != nil {
		t.Fatal(err)
	}
	if *downloads != 1 {
		t.Fatalf("downloads = %d, want 1: the second run had nothing new", *downloads)
	}
	assertNoWorkDir(t, dir)
}

func TestUpdateKeepsPackWhenTheNewOneIsBad(t *testing.T) {
	good := zipFiles(t, packFiles())
	without := func(name string) []byte {
		files := packFiles()
		delete(files, name)
		return zipFiles(t, files)
	}
	with := func(name string, content string) []byte {
		files := packFiles()
		files[name] = content
		return zipFiles(t, files)
	}
	tests := []struct {
		name    string
		archive []byte
		hash    string
		format  int
		wantErr string
	}{
		{name: "cut off", archive: good[:len(good)/2], hash: sha1Hex(good), format: 88, wantErr: "has hash"},
		{name: "not a zip", archive: []byte("<html>"), hash: sha1Hex([]byte("<html>")), format: 88, wantErr: "open pack"},
		{name: "no items", archive: without(itemPath), format: 88, wantErr: "nothing in assets/hypixel_skyblock/items/"},
		{name: "no pack.mcmeta", archive: without("pack.mcmeta"), format: 88, wantErr: "pack.mcmeta"},
		{name: "other format inside", archive: with("pack.mcmeta", `{"pack":{"pack_format":97}}`), format: 88, wantErr: "format 97, want 88"},
		{name: "path outside the pack", archive: with("../escape.json", "{}"), format: 88, wantErr: "unsafe entry"},
		{name: "format no longer listed", archive: good, format: 104, wantErr: "no longer lists pack format 88"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hash := tt.hash
			if hash == "" {
				hash = sha1Hex(tt.archive)
			}
			server, _ := servePack(t, tt.archive, hash, tt.format)
			dir := installPack(t, "")
			before := readFile(t, filepath.Join(dir, "meta.json"))

			_, err := update(t.Context(), server.Client(), server.URL+"/packs", dir, 0)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tt.wantErr)
			}
			if got := readFile(t, filepath.Join(dir, "meta.json")); got != before {
				t.Fatalf("meta.json changed to %s", got)
			}
			if _, err := os.Stat(filepath.Join(dir, "assets/hypixel_skyblock/items/item/removed.json")); err != nil {
				t.Fatalf("installed pack was touched: %v", err)
			}
			assertNoWorkDir(t, dir)
		})
	}
}

func assertNoWorkDir(t *testing.T, packDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(filepath.Dir(packDir)))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("work directory was left behind: %v", entries)
	}
}
