package main

import (
	"bytes"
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
