package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestOnboardBaseInputsReadsTheRequestedCommitFromTheSourceCheckout(t *testing.T) {
	t.Parallel()
	checkout := t.TempDir()
	deputyTestGit(t, checkout, "init", "-q")
	commit := func(lock string) string {
		t.Helper()
		for name, content := range map[string]string{"package.json": `{"scripts":{}}`, "package-lock.json": lock} {
			if err := os.WriteFile(filepath.Join(checkout, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		deputyTestGit(t, checkout, "add", "package.json", "package-lock.json")
		deputyTestGit(t, checkout, "commit", "-q", "-m", "inputs")
		return deputyTestGit(t, checkout, "rev-parse", "HEAD")
	}
	const (
		requestedLock = `{"lockfileVersion":3,"name":"requested"}`
		laterLock     = `{"lockfileVersion":3,"name":"later"}`
	)
	requested := commit(requestedLock)
	later := commit(laterLock)
	read := onboardBaseInputs("git", checkout)
	layout := domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}
	for commitSHA, lock := range map[string]string{requested: requestedLock, later: laterLock} {
		inputs, err := read(t.Context(), commitSHA, layout)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(lock))
		if inputs.CommitSHA != commitSHA || inputs.PackageLockSHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("inputs at %s = %+v, want that commit's package-lock.json", commitSHA, inputs)
		}
	}
	if _, err := onboardBaseInputs("git", "")(t.Context(), requested, layout); err == nil {
		t.Fatal("base inputs read with no -source checkout")
	}
}
