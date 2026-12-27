package notenoughupdates

import (
	"fmt"
	"os/exec"
	"strings"
)

// reloadParsedRepository drops the item caches, which were read from the old files, then re-parses the constants.
// The caches go first because parsing reads items through them (attribute shards do).
func reloadParsedRepository() error {
	CACHED_NEU_ITEMS.Clear()
	CACHED_NEU_ITEM_WIKIS.Clear()
	return ParseNEURepository()
}

func repoHead() string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	cmd.Dir = "NotEnoughUpdates-REPO"
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// StartInitialUpdate pulls the repository in the background once the first parse is done, then parses again.
// Updating while that first parse read the same files could hand it a half-written file.
func StartInitialUpdate() {
	go updateAndReload()
}

// updateAndReload pulls the repository and re-parses it if HEAD moved.
func updateAndReload() {
	if parsedHead == "" {
		parsedHead = repoHead() // the startup parse read this commit
	}
	if err := UpdateNEURepository(); err != nil {
		fmt.Printf("[NOT-ENOUGH-UPDATES] Failed to update repository: %v\n", err)
		return
	}
	head := repoHead()
	if parsedHead != "" && head == parsedHead {
		return
	}
	if err := reloadParsedRepository(); err != nil {
		fmt.Printf("[NOT-ENOUGH-UPDATES] Failed to parse updated repository: %v\n", err)
		return
	}
	parsedHead = head
}

// parsedHead is the commit the constants were last parsed from. Comparing against it, not the pre-update HEAD,
// makes a failed re-parse retry on the next cycle. Only updateAndReload touches it; its runs are 12h apart.
var parsedHead string
