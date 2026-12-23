package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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

func writeHostSetupToken(t *testing.T, stateDir, name string, token []byte) {
	t.Helper()
	hostTokens, err := claudetoken.Open(daemoncompose.ClaudeTokenStoreDir(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write(name, token, nil); err != nil {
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
			writeHostSetupToken(t, stateRoot, adoptClaudeVolume, []byte(authAddTestToken))
			got, err := reader.ReadUnheld(t.Context(), "claude-main/claude_code", 1)
			if err != nil || string(got.Reveal()) != authAddTestToken {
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

func TestAuthAdoptTakesTheDigestFromTheHostTokenStore(t *testing.T) {
	t.Parallel()
	f := newAuthAdoptFixture(t)
	if _, _, err := f.run(t, f.args()); err != nil {
		t.Fatalf("auth adopt: %v", err)
	}
	snap := f.snapshot(t)
	i := slices.IndexFunc(snap.Generations, func(generation domain.EnrollmentGeneration) bool {
		return generation.EnrollmentID == adoptClaudeEnrollment
	})
	want := domain.Digest(contentaddr.Sum([]byte(authAddTestToken)))
	if i < 0 || snap.Generations[i].StoreManifestDigest == nil || *snap.Generations[i].StoreManifestDigest != want {
		t.Fatalf("generations = %+v, want the Claude one to record %s", snap.Generations, want)
	}
}

func TestAuthAdoptRefusesAHostEntryItCannotUseWithoutPrintingIt(t *testing.T) {
	t.Parallel()
	const notASetupToken = "secret-fixture-0123456789abcdef-0123456789"
	for name, tc := range map[string]struct {
		arrange func(*testing.T, string)
		want    string
	}{
		"held only in a container volume": {
			func(t *testing.T, stateDir string) {
				if err := os.RemoveAll(daemoncompose.ClaudeTokenStoreDir(stateDir)); err != nil {
					t.Fatal(err)
				}
			},
			"a token held only in a container volume can't be adopted, so enroll the account with freesided auth add -client claude_code",
		},
		"not a setup token": {
			func(t *testing.T, stateDir string) {
				writeHostSetupToken(t, stateDir, adoptClaudeVolume, []byte(notASetupToken))
			},
			"input is not a Claude setup token",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAuthAdoptFixture(t)
			tc.arrange(t, filepath.Dir(f.dbPath))
			before := f.snapshot(t)
			var stdout, stderr bytes.Buffer
			err := runAuthAdoptCommand(t.Context(), f.args(), &stdout, &stderr, f.deps())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("auth adopt = %v, want %q", err, tc.want)
			}
			for _, token := range []string{authAddTestToken, notASetupToken} {
				if strings.Contains(err.Error()+stdout.String()+stderr.String(), token) {
					t.Fatal("auth adopt printed the token")
				}
			}
			if after := f.snapshot(t); !reflect.DeepEqual(before, after) {
				t.Fatalf("a refused adoption changed the store:\n%+v\n%+v", before, after)
			}
		})
	}
}

func TestAuthAdoptRefusesAStateDirThatDoesNotHoldTheDatabase(t *testing.T) {
	t.Parallel()
	f := newAuthAdoptFixture(t)
	if _, _, err := f.run(t, f.args("-state-dir", t.TempDir())); err == nil ||
		!strings.Contains(err.Error(), "is not the directory that holds the -db database") {
		t.Fatalf("auth adopt = %v, want the state directory refusal", err)
	}
}
