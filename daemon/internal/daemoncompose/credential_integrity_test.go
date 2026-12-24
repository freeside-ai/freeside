package daemoncompose

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/operations"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestCredentialIntegrityProbeRunOnce(t *testing.T) {
	t.Parallel()
	if replay := CredentialIntegrityProbe(nil).RunOnce(t.Context()); replay != nil {
		t.Error("a nil probe produced a replay, so a pass with no probe would claim it probed")
	}
	calls := 0
	failure := errors.New("probe failed")
	probe := CredentialIntegrityProbe(func(context.Context) ([]operations.CredentialIntegrityOutcome, error) {
		calls++
		if calls == 2 {
			return nil, failure
		}
		return []operations.CredentialIntegrityOutcome{{EnrollmentID: "claude-main/claude_code"}}, nil
	})
	first := probe.RunOnce(t.Context())
	if calls != 1 {
		t.Fatalf("RunOnce observed %d times, want once before it returns", calls)
	}
	for range 2 {
		outcomes, err := first(t.Context())
		if err != nil || len(outcomes) != 1 || calls != 1 {
			t.Fatalf("replay = %+v, %v after %d observations, want the first result and no new observation", outcomes, err, calls)
		}
	}
	second := probe.RunOnce(t.Context())
	if _, err := second(t.Context()); !errors.Is(err, failure) || calls != 2 {
		t.Errorf("second pass = %v after %d observations, want a fresh observation's own error", err, calls)
	}
}

func TestCodexIntegrityObservationFailsWithNoReviewRoot(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "review")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "auth.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProductionCredentialIntegrityObservers(ClaudeDriverConfig{ReviewInputRoot: root}, nil).codexStore(path); err != nil {
		t.Fatalf("store under the review root: %v", err)
	}
	_, err = ProductionCredentialIntegrityObservers(ClaudeDriverConfig{}, nil).codexStore(path)
	if err == nil || errors.Is(err, runnerio.ErrCredentialStoreAbsent) {
		t.Fatalf("observation with no review root = %v, want a failure that is not absence", err)
	}
}

func TestADamagedHostTokenIsFound(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	seedUsageEnrollment(t, st, "auth-claude", "enroll-claude", "pool-claude", domain.HarnessClientClaudeCode, at)
	hostTokens, err := openClaudeTokenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("store-enroll-claude", []byte(authAddTestToken), nil); err != nil {
		t.Fatal(err)
	}
	probe := NewCredentialIntegrityProbe(st,
		ProductionCredentialIntegrityObservers(ClaudeDriverConfig{}, hostTokens),
		time.Now, slog.New(slog.DiscardHandler))
	outcomes, err := probe(t.Context())
	if err != nil || len(outcomes) != 1 || outcomes[0].NotChecked != "" || !outcomes[0].CorruptionChecked || outcomes[0].CorruptionUnconfirmed {
		t.Fatalf("integrity pass = %+v, %v; want the damaged token confirmed", outcomes, err)
	}
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		marks, err := tx.GenerationIntegrityMarks(t.Context(), "enroll-claude", 1)
		if err == nil && len(marks) != 1 {
			err = fmt.Errorf("integrity marks = %+v, want one", marks)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAVolumeOnlyTokenStopsOnlyItsOwnEnrollment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := storetest.Open(t, filepath.Join(t.TempDir(), "freeside.db"), store.Options{})
	at := time.Now().UTC().Add(-time.Hour)
	for _, enrollment := range []string{"volume", "host"} {
		seedUsageStore(t, st, domain.AuthIdentityID("auth-"+enrollment), domain.ClientEnrollmentID("enroll-"+enrollment),
			domain.UsagePoolID("pool-"+enrollment), domain.HarnessClientClaudeCode, domain.AuthMethodSetupToken, at,
			"store-"+enrollment, domain.Digest(contentaddr.Sum([]byte(authAddTestToken))))
	}
	hostTokens, err := openClaudeTokenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := hostTokens.Write("store-host", []byte(authAddTestToken), nil); err != nil {
		t.Fatal(err)
	}
	reader := hostTokenReader(st, hostTokens, time.Now, nil)
	if _, err := reader.Read(ctx, "enroll-host", 1); err != nil {
		t.Fatalf("the enrollment with a host token = %v, want it to launch", err)
	}
	if _, err := reader.Read(ctx, "enroll-volume", 1); !errors.Is(err, runnerio.ErrCredentialStoreAbsent) ||
		!strings.Contains(err.Error(), "enroll-volume") {
		t.Fatalf("the enrollment with only a volume = %v, want a refusal naming it", err)
	}

	var logs bytes.Buffer
	if err := warnOfUnusableSetupTokens(ctx, st, hostTokens, time.Now, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatalf("the start = %v, want it to go on", err)
	}
	if got := logs.String(); !strings.Contains(got, "enroll-volume") || strings.Contains(got, "enroll-host") {
		t.Fatalf("logs = %s, want only the enrollment with no host token", got)
	}

	probe := NewCredentialIntegrityProbe(st,
		ProductionCredentialIntegrityObservers(ClaudeDriverConfig{}, hostTokens), time.Now, slog.New(slog.DiscardHandler))
	if _, err := probe(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		marks, err := tx.GenerationIntegrityMarks(ctx, "enroll-volume", 1)
		if err == nil && len(marks) != 0 {
			err = fmt.Errorf("integrity marks = %+v, want none", marks)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
