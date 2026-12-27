// Command hypixelpack updates assets/resourcepacks/Hypixel_Pack to the SkyBlock pack Hypixel currently serves.
//
//	go run ./cmd/hypixelpack
//
// It does nothing when that pack is already installed. .github/workflows/hypixel-pack.yml runs it on a schedule.
package main

import (
	"archive/zip"
	"context"
	"crypto/sha1" // #nosec G505 -- Hypixel publishes SHA-1 hashes, the ones Minecraft checks packs with.
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

const (
	packsURL     = "https://api.hypixel.net/v2/resources/packs"
	skyBlockPack = "SkyBlock"

	maxListSize     = 1 << 20
	maxDownloadSize = 256 << 20
	maxUnpackedSize = 1 << 30
)

// requiredDirs must all hold files: a pack without them can't draw a single SkyBlock item.
var requiredDirs = []string{
	"assets/hypixel_skyblock/items/",
	"assets/hypixel_skyblock/models/",
	"assets/hypixel_skyblock/textures/",
}

type packList struct {
	Success bool   `json:"success"`
	Cause   string `json:"cause"`
	Packs   []struct {
		ID          string        `json:"id"`
		LastUpdated int64         `json:"lastUpdated"`
		Versions    []packVersion `json:"versions"`
	} `json:"packs"`
}

type packVersion struct {
	PackFormat  int    `json:"packFormat"`
	Hash        string `json:"hash"`
	URL         string `json:"url"`
	LastUpdated int64  `json:"-"`
}

// packMeta is the pack's meta.json. Hash is the SHA-1 of the zip the files came from.
type packMeta struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Hash     string `json:"hash,omitempty"`
	Author   string `json:"author"`
	URL      string `json:"url"`
	Icon     string `json:"icon"`
	Priority int    `json:"priority"`
}

func main() {
	dir := flag.String("dir", filepath.Join("assets", "resourcepacks", "Hypixel_Pack"), "the installed pack")
	format := flag.Int("format", 0, "pack format to install (default: the installed pack's)")
	flag.Parse()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	client := &http.Client{Timeout: 5 * time.Minute}
	message, err := update(ctx, client, packsURL, *dir, *format)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hypixelpack:", err)
		cancel()
		os.Exit(1)
	}
	fmt.Println(message)
}

// update installs the listed pack in packDir when it isn't the installed one, and says what it did.
func update(ctx context.Context, client *http.Client, listURL string, packDir string, format int) (string, error) {
	metaBytes, err := os.ReadFile(filepath.Join(packDir, "meta.json"))
	if err != nil {
		return "", err
	}
	var meta packMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return "", fmt.Errorf("read meta.json: %w", err)
	}
	if format == 0 {
		mcmeta, err := os.ReadFile(filepath.Join(packDir, "pack.mcmeta"))
		if err != nil {
			return "", err
		}
		if format, err = packFormat(mcmeta); err != nil {
			return "", err
		}
	}

	latest, err := latestVersion(ctx, client, listURL, format)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(latest.Hash, meta.Hash) {
		return fmt.Sprintf("Hypixel pack %s is up to date", meta.Version), nil
	}

	// Next to resourcepacks/ rather than inside it, where the backend would read it as another pack. It has to be on
	// the same filesystem for the renames in replaceDir.
	workDir, err := os.MkdirTemp(filepath.Dir(filepath.Dir(filepath.Clean(packDir))), ".hypixelpack-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	archivePath := filepath.Join(workDir, "pack.zip")
	if err := download(ctx, client, latest, archivePath); err != nil {
		return "", err
	}
	newDir := filepath.Join(workDir, "new")
	if err := unpack(archivePath, newDir, format); err != nil {
		return "", err
	}

	previous := meta.Version
	meta.Version = time.UnixMilli(latest.LastUpdated).UTC().Format("02-01-2006")
	meta.Hash = strings.ToLower(latest.Hash)
	if err := addOwnFiles(packDir, newDir, meta); err != nil {
		return "", err
	}
	if err := replaceDir(packDir, newDir, filepath.Join(workDir, "old")); err != nil {
		return "", err
	}
	return fmt.Sprintf("Updated the Hypixel pack from %s to %s (%s)", previous, meta.Version, meta.Hash), nil
}

func latestVersion(ctx context.Context, client *http.Client, listURL string, format int) (packVersion, error) {
	body, err := get(ctx, client, listURL)
	if err != nil {
		return packVersion{}, err
	}
	defer func() { _ = body.Close() }()

	var list packList
	if err := json.NewDecoder(io.LimitReader(body, maxListSize)).Decode(&list); err != nil {
		return packVersion{}, fmt.Errorf("read %s: %w", listURL, err)
	}
	if !list.Success {
		return packVersion{}, fmt.Errorf("%s failed: %s", listURL, list.Cause)
	}

	for _, pack := range list.Packs {
		if pack.ID != skyBlockPack {
			continue
		}
		formats := make([]int, 0, len(pack.Versions))
		for _, version := range pack.Versions {
			if version.PackFormat != format {
				formats = append(formats, version.PackFormat)
				continue
			}
			if version.Hash == "" || version.URL == "" || pack.LastUpdated <= 0 {
				return packVersion{}, fmt.Errorf("the listing of pack format %d is incomplete", format)
			}
			version.LastUpdated = pack.LastUpdated
			return version, nil
		}
		return packVersion{}, fmt.Errorf("hypixel no longer lists pack format %d, only %v: check that the renderer handles one of those and pass it with -format", format, formats)
	}
	return packVersion{}, fmt.Errorf("%s lists no %s pack", listURL, skyBlockPack)
}

// download saves the pack to path and checks it against the listed hash, so a cut-off download is refused.
func download(ctx context.Context, client *http.Client, version packVersion, path string) error {
	body, err := get(ctx, client, version.URL)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()

	file, err := os.Create(path)
	if err != nil {
		return err
	}
	sum := sha1.New() // #nosec G401 -- see the import.
	size, err := io.Copy(io.MultiWriter(file, sum), io.LimitReader(body, maxDownloadSize+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("download %s: %w", version.URL, err)
	}
	if size > maxDownloadSize {
		return fmt.Errorf("%s is larger than %d bytes", version.URL, maxDownloadSize)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); !strings.EqualFold(got, version.Hash) {
		return fmt.Errorf("%s has hash %s, want %s", version.URL, got, version.Hash)
	}
	return nil
}

func get(ctx context.Context, client *http.Client, url string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("%s answered %s", url, response.Status)
	}
	return response.Body, nil
}

// unpack extracts the zip into dir and checks that it is a SkyBlock pack of the given format. Reading an entry to its
// end also checks its CRC.
func unpack(archivePath string, dir string, format int) error {
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open pack: %w", err)
	}
	defer func() { _ = archive.Close() }()

	found := make(map[string]bool, len(requiredDirs))
	remaining := int64(maxUnpackedSize)
	for _, entry := range archive.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if !entry.Mode().IsRegular() || !filepath.IsLocal(entry.Name) || strings.Contains(entry.Name, `\`) {
			return fmt.Errorf("pack has an unsafe entry %q", entry.Name)
		}
		// 21 MB that nothing here plays.
		if strings.HasPrefix(entry.Name, "assets/hypixel_skyblock/sounds") {
			continue
		}
		written, err := extract(entry, filepath.Join(dir, filepath.FromSlash(entry.Name)), remaining)
		if err != nil {
			return fmt.Errorf("unpack %s: %w", entry.Name, err)
		}
		remaining -= written
		for _, required := range requiredDirs {
			if strings.HasPrefix(entry.Name, required) {
				found[required] = true
			}
		}
	}

	for _, required := range requiredDirs {
		if !found[required] {
			return fmt.Errorf("pack has nothing in %s", required)
		}
	}
	mcmeta, err := os.ReadFile(filepath.Join(dir, "pack.mcmeta"))
	if err != nil {
		return err
	}
	got, err := packFormat(mcmeta)
	if err != nil {
		return err
	}
	if got != format {
		return fmt.Errorf("pack has format %d, want %d", got, format)
	}
	return nil
}

func extract(entry *zip.File, path string, limit int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	reader, err := entry.Open()
	if err != nil {
		return 0, err
	}
	defer func() { _ = reader.Close() }()

	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	written, err := io.Copy(file, io.LimitReader(reader, limit+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return 0, err
	}
	if written > limit {
		return 0, fmt.Errorf("pack unpacks to more than %d bytes", int64(maxUnpackedSize))
	}
	return written, nil
}

func packFormat(mcmeta []byte) (int, error) {
	var parsed struct {
		Pack struct {
			PackFormat int `json:"pack_format"`
		} `json:"pack"`
	}
	if err := json.Unmarshal(mcmeta, &parsed); err != nil {
		return 0, fmt.Errorf("read pack.mcmeta: %w", err)
	}
	if parsed.Pack.PackFormat <= 0 {
		return 0, errors.New("pack.mcmeta has no pack_format")
	}
	return parsed.Pack.PackFormat, nil
}

// addOwnFiles puts the two files that aren't Hypixel's next to theirs: meta.json and the icon.
func addOwnFiles(packDir string, newDir string, meta packMeta) error {
	metaBytes, err := json.MarshalIndent(meta, "", "    ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(newDir, "meta.json"), metaBytes, 0o644); err != nil {
		return err
	}
	icon, err := os.ReadFile(filepath.Join(packDir, "pack.webp"))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(newDir, "pack.webp"), icon, 0o644)
}

// replaceDir moves newDir over dir, and puts the old one back if that fails.
func replaceDir(dir string, newDir string, oldDir string) error {
	if err := os.Rename(dir, oldDir); err != nil {
		return err
	}
	if err := os.Rename(newDir, dir); err != nil {
		return errors.Join(err, os.Rename(oldDir, dir))
	}
	return nil
}
