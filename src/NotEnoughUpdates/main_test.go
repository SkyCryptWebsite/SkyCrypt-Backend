package notenoughupdates

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFailedUpdateKeepsRepository(t *testing.T) {
	t.Chdir(t.TempDir())
	origin := filepath.Join(t.TempDir(), "origin")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "--quiet", "--initial-branch", "master", origin)
	git("-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "first")

	previous := repoURL
	repoURL = "file://" + origin
	t.Cleanup(func() { repoURL = previous })
	if err := InitializeNEURepository(); err != nil {
		t.Fatal(err)
	}
	item := filepath.Join(repoDir, "item.json")
	if err := os.WriteFile(item, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(origin, origin+".down"); err != nil {
		t.Fatal(err)
	}
	if err := UpdateNEURepository(); err == nil {
		t.Error("the update reported success without its origin")
	}
	if _, err := os.Stat(item); err != nil {
		t.Fatalf("the failed update removed the old data: %v", err)
	}

	// The origin is back, but the local clone is broken: a new one replaces it.
	if err := os.Rename(origin+".down", origin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "HEAD"), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UpdateNEURepository(); err != nil {
		t.Fatal(err)
	}
	if repoHead() == "" {
		t.Error("no readable clone after the update")
	}
	if left, _ := filepath.Glob(repoDir + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
