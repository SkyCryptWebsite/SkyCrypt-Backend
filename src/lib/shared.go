package lib

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var CACHE_DIR = defaultCacheDir()

var appRootDir = sync.OnceValues(findAppRoot)

func defaultCacheDir() string {
	root, err := appRootDir()
	if err != nil {
		return "cache"
	}

	return filepath.Join(root, "cache")
}

func findAppRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current working directory: %w", err)
	}

	for {
		if dirExists(filepath.Join(cwd, "assets", "resourcepacks")) {
			return cwd, nil
		}

		parent := filepath.Dir(cwd)
		if parent == cwd {
			return "", fmt.Errorf("failed to find app root from %s", cwd)
		}
		cwd = parent
	}
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
