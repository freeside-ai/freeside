package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func writeHostSetupToken(t *testing.T, stateDir, name string, token []byte, volumeDigests ...domain.Digest) {
	t.Helper()
	hostTokens, err := claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write(name, token, volumeDigests); err != nil {
		t.Fatal(err)
	}
}

func TestHostOnlyEnrollmentNeedsNoContainer(t *testing.T) {
	t.Parallel()
	const name = "claude-auth"
	token := "sk-ant-oat01-" + strings.Repeat("x", runnerio.MinSetupTokenBytes)
	enrolled, empty := t.TempDir(), t.TempDir()
	writeHostSetupToken(t, enrolled, name, []byte(token))
	noContainer := filepath.Join(t.TempDir(), "no-container-cli")

	t.Run("preflight", func(t *testing.T) {
		t.Parallel()
		check := func(stateRoot string) error {
			return productionPreflightEnvironment{}.CheckWriterCredential(
				t.Context(), noContainer, name, "exporter", stateRoot, nil)
		}
		if err := check(enrolled); err != nil {
			t.Fatalf("host-only enrollment: %v", err)
		}
		if err := check(empty); err == nil {
			t.Fatal("an enrollment with no host entry passed without a container CLI")
		}
		if _, err := os.Lstat(daemoncompose.ClaudeTokenStoreDir(empty)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("preflight created a token store: %v", err)
		}
	})
	t.Run("preflight judgment roles", func(t *testing.T) {
		t.Parallel()
		f := newAuthAdoptFixture(t)
		if _, _, err := f.run(t, f.args()); err != nil {
			t.Fatalf("auth adopt: %v", err)
		}
		stateRoot := t.TempDir()
		f.withStore(t, func(st *store.Store) {
			reader, err := preflightCredentialReader(st, preflightConfig{ContainerBin: noContainer}, stateRoot, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadUnheld(t.Context(), "claude-main/claude_code", 1); err == nil {
				t.Fatal("an enrollment with no host entry was read without a container CLI")
			}
			storeDir := daemoncompose.ClaudeTokenStoreDir(stateRoot)
			if _, err := os.Lstat(storeDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preflight created %s: %v", storeDir, err)
			}
			recorded := domain.Digest(contentaddr.Sum([]byte("tree of " + adoptClaudeVolume)))
			writeHostSetupToken(t, stateRoot, adoptClaudeVolume, []byte(token), recorded)
			got, err := reader.ReadUnheld(t.Context(), "claude-main/claude_code", 1)
			if err != nil || string(got.Reveal()) != token {
				t.Fatalf("host-only enrollment read failed: %v", err)
			}
		})
	})
	t.Run("probe-lineup", func(t *testing.T) {
		t.Parallel()
		read := func(stateRoot string) (runnerio.SetupToken, error) {
			var settings loadedDeputySettings
			settings.AgentTree.AuthVolume = name
			prober := productionLineupProber{
				settings: &settings, stateRoot: stateRoot, runtime: ward.NewCLIRuntime(noContainer),
			}
			return prober.setupToken(t.Context())
		}
		got, err := read(enrolled)
		if err != nil || string(got.Reveal()) != token {
			t.Fatalf("host-only enrollment read failed: %v", err)
		}
		if _, err := read(empty); err == nil {
			t.Fatal("an enrollment with no host entry passed without a container CLI")
		}
	})
}
