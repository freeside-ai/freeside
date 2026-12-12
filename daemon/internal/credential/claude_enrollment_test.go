package credential

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/claudeinference"
	"github.com/freeside-ai/freeside/daemon/internal/claudetoken"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

var claudeEnrollmentTestAt = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

type claudeEnrollmentRig struct {
	store  *store.Store
	tokens *claudetoken.Store
	cfg    ClaudeEnrollmentConfig
}

func newClaudeEnrollmentRig(t *testing.T, cliBody string) *claudeEnrollmentRig {
	t.Helper()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	tokens, err := claudetoken.Open(filepath.Join(t.TempDir(), "claude-tokens"))
	if err != nil {
		t.Fatal(err)
	}
	return &claudeEnrollmentRig{store: st, tokens: tokens, cfg: ClaudeEnrollmentConfig{
		Token: fixtureToken(t), AuthIdentityID: "claude-main", EnrollmentID: "claude-main/claude_code",
		Route: "anthropic-subscription", CostOwner: "operator", AccountBinding: "acct-fixture-1234",
		EntryName: "freeside-claude-main-auth", Store: NewEnrollmentStore(st), HostTokens: tokens,
		CLI: fakeClaudeCLI(t, cliBody), Now: func() time.Time { return claudeEnrollmentTestAt },
	}}
}

func fakeClaudeCLI(t *testing.T, body string) *claudeinference.Driver {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude")
	script := []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo '2.1.346 (Claude Code)'; exit 0; fi\n" + body)
	execfixture.Write(t, path, script, 0o700)
	sum := sha256.Sum256(script)
	driver, err := claudeinference.New(claudeinference.Config{Binary: path, SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	return driver
}

func answering(isError bool, result, status string) string {
	return "printf '%s' '" + string(claudeResultLine(isError, result)) + "'\nexit " + status + "\n"
}

func (r *claudeEnrollmentRig) generation(t *testing.T) (domain.EnrollmentGeneration, error) {
	t.Helper()
	var generation domain.EnrollmentGeneration
	err := r.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		generation, err = tx.CurrentEnrollmentGeneration(t.Context(), r.cfg.EnrollmentID)
		return err
	})
	return generation, err
}

func (r *claudeEnrollmentRig) assertNothingEnrolled(t *testing.T) {
	t.Helper()
	if _, err := r.tokens.Read(r.cfg.EntryName); !errors.Is(err, claudetoken.ErrAbsent) {
		t.Fatalf("host entry after a failed enrollment = %v, want absent", err)
	}
	if _, err := r.generation(t); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("generation after a failed enrollment = %v, want none", err)
	}
}

func TestEnrollClaudeSetupTokenRecordsTheHostEntryAndItsGeneration(t *testing.T) {
	t.Parallel()
	record := t.TempDir()
	rig := newClaudeEnrollmentRig(t, `cat <&3 > '`+record+`/credential'
printf '%s\n' "$@" > '`+record+`/argv'
env > '`+record+`/env'
cat > '`+record+`/stdin'
`+answering(false, "OK", "0"))
	result, err := EnrollClaudeSetupToken(t.Context(), rig.cfg)
	if err != nil {
		t.Fatal(err)
	}
	digest := domain.Digest(contentaddr.Sum([]byte(setupTokenFixture)))
	want := ClaudeEnrollmentResult{
		AuthIdentityID: "claude-main", EnrollmentID: "claude-main/claude_code",
		AuthStoreVolume: "freeside-claude-main-auth", StoreManifestDigest: digest, Generation: 1,
	}
	if !reflect.DeepEqual(result, want) {
		t.Fatalf("result = %+v, want %+v", result, want)
	}
	entry, err := rig.tokens.Read(rig.cfg.EntryName)
	if err != nil {
		t.Fatal(err)
	}
	if string(entry.Token) != setupTokenFixture || entry.TokenDigest != digest || len(entry.VolumeDigests) != 0 {
		t.Fatal("the host entry does not hold the entered token alone")
	}
	generation, err := rig.generation(t)
	if err != nil {
		t.Fatal(err)
	}
	if generation.Ordinal != 1 || generation.AuthStoreVolume != rig.cfg.EntryName ||
		generation.StoreManifestDigest == nil || !entry.Matches(*generation.StoreManifestDigest) {
		t.Fatalf("generation = %+v", generation)
	}
	for name, carries := range map[string]bool{"credential": true, "argv": false, "env": false, "stdin": false} {
		seen, err := os.ReadFile(filepath.Join(record, name)) //nolint:gosec // G304: test-owned record directory
		if err != nil {
			t.Fatal(err)
		}
		if carries {
			if string(seen) != setupTokenFixture {
				t.Errorf("the CLI read another token from its descriptor")
			}
			continue
		}
		assertNoSetupToken(t, string(seen))
	}
	if err := rig.store.Read(t.Context(), func(tx *store.ReadTx) error {
		lease, err := tx.GetAuthStoreMutationLease(t.Context(), rig.cfg.AuthIdentityID)
		if err == nil && lease.HeldAt(claudeEnrollmentTestAt.Add(time.Second)) {
			t.Error("enrollment left its mutation lease held")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollClaudeSetupTokenRecordsNothingUntilTheProbePasses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cli  string
		want error
		says string
	}{
		"rejected": {
			cli:  answering(true, `API Error: 401 {"error":{"type":"authentication_error"}}`, "1"),
			want: ErrSetupTokenRejected, says: "claude setup-token",
		},
		"rejected echoing the token": {
			cli:  answering(true, "API Error: 401 authentication_error for token "+setupTokenFixture, "1"),
			want: ErrSetupTokenRejected, says: claudeProbeRefusalWithheld,
		},
		"provider unreachable": {
			cli: "echo 'connect ETIMEDOUT' >&2\nexit 1\n", want: ErrClaudeProviderUnavailable, says: "connect ETIMEDOUT",
		},
		"provider error": {
			cli:  answering(true, `API Error: 529 {"error":{"type":"overloaded_error"}}`, "1"),
			want: ErrClaudeProviderUnavailable, says: "overloaded_error",
		},
		"unreadable output echoing the token": {
			cli: "cat <&3 >&2\nexit 1\n", want: ErrClaudeProviderUnavailable, says: claudeProbeRefusalWithheld,
		},
		"probe past its output bound": {
			cli:  "cat <&3\nhead -c 70000 /dev/zero\n",
			want: ErrClaudeProviderUnavailable, says: "overflowed its output bound",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newClaudeEnrollmentRig(t, tc.cli)
			_, err := EnrollClaudeSetupToken(t.Context(), rig.cfg)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want %v saying %q", err, tc.want, tc.says)
			}
			if errors.Is(err, ErrSetupTokenRejected) && errors.Is(err, ErrClaudeProviderUnavailable) {
				t.Fatalf("err = %v wraps both classes", err)
			}
			assertNoSetupToken(t, err.Error())
			rig.assertNothingEnrolled(t)

			rig.cfg.CLI = fakeClaudeCLI(t, answering(false, "OK", "0"))
			if _, err := EnrollClaudeSetupToken(t.Context(), rig.cfg); err != nil {
				t.Fatalf("rerun after the failure = %v", err)
			}
		})
	}
}

func TestEnrollClaudeSetupTokenRerunReplacesTheEntryOfAFailedAppend(t *testing.T) {
	t.Parallel()
	rig := newClaudeEnrollmentRig(t, answering(false, "OK", "0"))
	now := rig.cfg.Now
	calls := 0
	rig.cfg.Now = func() time.Time {
		calls++
		if calls == 1 {
			return claudeEnrollmentTestAt
		}
		return claudeEnrollmentTestAt.Add(claudeEnrollmentLease + time.Minute)
	}
	if _, err := EnrollClaudeSetupToken(t.Context(), rig.cfg); !errors.Is(err, store.ErrEnrollmentLeaseNotHeld) {
		t.Fatalf("append past the lease = %v, want ErrEnrollmentLeaseNotHeld", err)
	}
	if _, err := rig.generation(t); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("generation after a failed append = %v, want none", err)
	}

	replacement := []byte("sk-ant-" + "oat01-second-token-value-0123456789abcdef")
	token, err := runnerio.NewSetupToken(replacement)
	if err != nil {
		t.Fatal(err)
	}
	rig.cfg.Token = token
	rig.cfg.Now = func() time.Time { return now().Add(time.Hour) }
	result, err := EnrollClaudeSetupToken(t.Context(), rig.cfg)
	if err != nil || result.Generation != 1 {
		t.Fatalf("rerun = %+v, %v", result, err)
	}
	entry, err := rig.tokens.Read(rig.cfg.EntryName)
	if err != nil || string(entry.Token) != string(replacement) || !entry.Matches(result.StoreManifestDigest) {
		t.Fatalf("the rerun left the failed attempt's entry (err %v)", err)
	}
}

func TestEnrollClaudeSetupTokenRefusesANameOrClientAlreadyEnrolled(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*ClaudeEnrollmentConfig)
		want   error
	}{
		"the enrolled client": {
			change: func(cfg *ClaudeEnrollmentConfig) {},
			want:   runnerio.ErrEnrollmentExists,
		},
		"another identity on the same name": {
			change: func(cfg *ClaudeEnrollmentConfig) {
				cfg.AuthIdentityID, cfg.EnrollmentID = "claude-b", "claude-b/claude_code"
				cfg.AccountBinding = "acct-fixture-5678"
			},
			want: ErrHostEntryInUse,
		},
		"an unsafe name": {
			change: func(cfg *ClaudeEnrollmentConfig) { cfg.EntryName = "../escape" },
			want:   claudetoken.ErrInvalidName,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newClaudeEnrollmentRig(t, answering(false, "OK", "0"))
			if _, err := EnrollClaudeSetupToken(t.Context(), rig.cfg); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "ran")
			second := rig.cfg
			second.CLI = fakeClaudeCLI(t, "touch '"+marker+"'\n"+answering(false, "OK", "0"))
			token, err := runnerio.NewSetupToken([]byte("sk-ant-" + "oat01-second-token-value-0123456789abcdef"))
			if err != nil {
				t.Fatal(err)
			}
			second.Token = token
			tc.change(&second)
			if _, err := EnrollClaudeSetupToken(t.Context(), second); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a refused enrollment ran the CLI: %v", err)
			}
			entry, err := rig.tokens.Read(rig.cfg.EntryName)
			if err != nil || string(entry.Token) != setupTokenFixture {
				t.Fatalf("a refused enrollment changed the first entry (err %v)", err)
			}
		})
	}
}

func TestRefuseUsedEntryNameReadsEveryIdentityAndGeneration(t *testing.T) {
	t.Parallel()
	rig := newClaudeEnrollmentRig(t, answering(false, "OK", "0"))
	if _, err := EnrollClaudeSetupToken(t.Context(), rig.cfg); err != nil {
		t.Fatal(err)
	}
	digest := domain.Digest(contentaddr.Sum([]byte(setupTokenFixture)))
	at := claudeEnrollmentTestAt.Add(time.Hour)
	if err := rig.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		lease, err := tx.AcquireAuthStoreMutationLeaseBound(t.Context(), rig.cfg.AuthIdentityID, "second",
			&domain.LeaseGenerationBinding{
				EnrollmentID: rig.cfg.EnrollmentID, AuthStoreVolume: "second-name", Generation: 1,
				StoreManifestDigest: &digest,
			}, at, at.Add(time.Minute))
		if err != nil {
			return err
		}
		_, err = tx.AppendEnrollmentGeneration(t.Context(), domain.EnrollmentGeneration{
			EnrollmentID: rig.cfg.EnrollmentID, AuthStoreVolume: "second-name", StoreManifestDigest: &digest,
			LeaseFence: lease.Fence, AccountBinding: rig.cfg.AccountBinding, RecordedAt: at,
		}, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	other := rig.cfg
	other.AuthIdentityID, other.EntryName, other.AccountBinding = "claude-b", "never-enrolled", "acct-fixture-5678"
	identity, _ := other.records(digest)
	if err := rig.store.Write(t.Context(), func(tx *store.WriteTx) error {
		return tx.RecordAuthIdentity(t.Context(), identity, at)
	}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]error{
		rig.cfg.EntryName: ErrHostEntryInUse, strings.ToUpper(rig.cfg.EntryName): ErrHostEntryInUse,
		"second-name": ErrHostEntryInUse, "Second-Name": ErrHostEntryInUse,
		"never-enrolled": ErrHostEntryInUse, "unused": nil,
	} {
		err := rig.store.Read(t.Context(), func(tx *store.ReadTx) error {
			return refuseUsedEntryName(t.Context(), tx, rig.cfg.AuthIdentityID, name)
		})
		if !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", name, err, want)
		}
	}
}

func TestDiscoverClaudeModelsRunsTheHostCLI(t *testing.T) {
	t.Parallel()
	report, err := DiscoverClaudeModels(t.Context(),
		fakeClaudeCLI(t, "cat >/dev/null\nprintf '%s\\n' '"+claudeInitializeAnswer+"'\n"), fixtureToken(t))
	if err != nil {
		t.Fatal(err)
	}
	if report.CLIBuild != "2.1.346 (Claude Code)" || !reflect.DeepEqual(report.Models, wantClaudeModels()) {
		t.Fatalf("report = %+v", report)
	}
	_, err = DiscoverClaudeModels(t.Context(),
		fakeClaudeCLI(t, "cat <&3\nprintf '%s\\n' '"+claudeInitializeAnswer+"'\n"), fixtureToken(t))
	if !errors.Is(err, runnerio.ErrModelReportCarriesCredential) {
		t.Fatalf("a report echoing the token = %v, want ErrModelReportCarriesCredential", err)
	}
}
