package notenoughupdates

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const repoDir = "NotEnoughUpdates-REPO"

var repoURL = "https://github.com/NotEnoughUpdates/NotEnoughUpdates-REPO"

func InitializeNEURepository() error {
	gitDir := filepath.Join(repoDir, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		if err := cloneRepository(repoDir); err != nil {
			return err
		}
		fmt.Println("[NOT-ENOUGH-UPDATES] Repository cloned successfully")
	} else {
		fmt.Println("[NOT-ENOUGH-UPDATES] Repository already exists")
	}

	return nil
}

func cloneRepository(dir string) error {
	fmt.Println("[NOT-ENOUGH-UPDATES] Cloning NEU repository...")

	cmd := exec.Command("git", "clone", "--depth", "1", "--single-branch", "--branch", "master", repoURL, dir)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to clone repository: %w", err)
	}
	return nil
}

// replaceRepository swaps in a new clone. The old files stay until the clone is complete, so an update that fails
// because GitHub is down doesn't take the item data with it.
func replaceRepository() error {
	next, old := repoDir+".new", repoDir+".old"
	for _, leftover := range []string{next, old} {
		if err := os.RemoveAll(leftover); err != nil {
			return err
		}
	}
	if err := cloneRepository(next); err != nil {
		return err
	}
	if err := os.Rename(repoDir, old); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(next, repoDir); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

func UpdateNEURepository() error {
	beforeCmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	beforeCmd.Dir = repoDir
	beforeHashBytes, _ := beforeCmd.Output()
	beforeHash := strings.TrimSpace(string(beforeHashBytes))

	fetchCmd := exec.Command("git", "fetch", "--depth", "1", "origin", "master")
	fetchCmd.Dir = repoDir
	output, err := fetchCmd.CombinedOutput()

	if err == nil {
		// Reset to origin/master to handle divergent branches gracefully
		resetCmd := exec.Command("git", "reset", "--hard", "origin/master")
		resetCmd.Dir = repoDir
		resetOutput, resetErr := resetCmd.CombinedOutput()
		output = append(output, resetOutput...)
		err = resetErr
	}

	if err != nil {
		outputStr := string(output)
		fmt.Printf("[NOT-ENOUGH-UPDATES] Update failed (%v: %s), cloning it again...\n", err, outputStr)
		if replaceErr := replaceRepository(); replaceErr != nil {
			return fmt.Errorf("failed to re-clone repository: %w", replaceErr)
		}

		fmt.Println("[NOT-ENOUGH-UPDATES] Repository re-cloned successfully")
		return nil
	}

	afterCmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	afterCmd.Dir = repoDir
	afterHashBytes, err := afterCmd.Output()
	if err != nil {
		return fmt.Errorf("failed to get HEAD: %w", err)
	}
	afterHash := strings.TrimSpace(string(afterHashBytes))

	if beforeHash != "" && beforeHash == afterHash {
		fmt.Println("[NOT-ENOUGH-UPDATES] Repository is already up to date")
		return nil
	}

	fmt.Printf("[NOT-ENOUGH-UPDATES] Updated to commit: %s\n", afterHash)

	return nil
}
