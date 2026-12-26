package daemoncompose

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/publish/publishtest"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

type drainFixture struct {
	store        *store.Store
	janitor      *publish.InstallationJanitor
	mints        atomic.Int32
	revokeStatus atomic.Int32
	drain        engine.UpdateDrain
}

func newDrainFixture(t *testing.T) *drainFixture {
	t.Helper()
	f := &drainFixture{}
	f.revokeStatus.Store(http.StatusNoContent)
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	ks, err := publish.NewKeystore(publishtest.HoldAuthority(t, state), filepath.Join(root, "credentials"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.SaveApp(publish.AppCredentials{
		Owner: "example", OwnerID: 42, Visibility: publish.AppVisibilityPublic,
		AppID: 91, Name: "Freeside Example", Slug: "freeside-example", ClientID: "Iv1.example", Key: setupTestKey(t),
	}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":777,"app_id":91,"target_id":42,"repository_selection":"selected","account":{"login":"example","id":42}}]`)
		case "/app/installations/777/access_tokens":
			f.mints.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"fixture-drain-token","expires_at":%q,"permissions":{"metadata":"read"},"repository_selection":"selected"}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"id":44}]}`)
		case "/installation/token":
			w.WriteHeader(int(f.revokeStatus.Load()))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})))
	t.Cleanup(srv.Close)
	f.store = storetest.Open(t, filepath.Join(root, "freeside.db"), store.Options{})
	recorder, err := publish.NewStoreRecorder(f.store)
	if err != nil {
		t.Fatal(err)
	}
	ports := &supervisionJanitorPorts{}
	f.janitor, err = publish.NewInstallationJanitor(ks, srv.Client(), srv.URL, ports, ports, recorder, recorder, time.Now, 4)
	if err != nil {
		t.Fatal(err)
	}
	f.drain = engine.UpdateDrain{Store: f.store, Build: domain.Digest("sha256:" + strings.Repeat("b", 64)), Now: time.Now}
	return f
}

func (f *drainFixture) strikes(t *testing.T) int {
	t.Helper()
	var strikes []store.InstallationMintStrike
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) (err error) {
		strikes, err = tx.InstallationMintStrikes(t.Context(), 777)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return len(strikes)
}

func TestUpdateDrainWaitsForTheJanitorToRevokeItsToken(t *testing.T) {
	t.Parallel()
	f := newDrainFixture(t)
	session, err := startJanitorSession(t.Context(), f.janitor, []int64{91})
	if err != nil {
		t.Fatal(err)
	}
	host := NewOnboardHost(t.Context(), OnboardHostConfig{Store: f.store, Janitor: f.janitor})
	t.Cleanup(func() { _ = host.Close(t.Context()) })
	late := &StartupBindings{}
	late.claude.Store(&ClaudeComposition{janitor: session})
	attention := signet.NewService(f.store, signet.WithJanitorQuiesce(late.janitorQuiesced))
	failures := newScheduledFailureTracker(time.Now, nil)
	schedule := func() {
		t.Helper()
		if got, err := scheduledJanitorPass(t.Context(), f.store, session, failures); err != nil || got.Outcome != domain.OutcomeHandled {
			t.Fatalf("scheduled pass = %v, %v", got, err)
		}
	}
	requireReadiness := func(ready bool, janitorBlocks bool) {
		t.Helper()
		report, err := attention.RestartReadinessReport(t.Context(), domain.KeepCordonedNone, false)
		if err != nil {
			t.Fatal(err)
		}
		blockers := report.Readiness.Blockers
		blocked := len(blockers) == 1 && len(report.Details) == 1 &&
			blockers[0] == domain.RestartBlocker{Kind: domain.RestartBlockerCredentialLease, Count: 1}
		if report.Readiness.Ready != ready || blocked != janitorBlocks || (!janitorBlocks && len(blockers) != 0) {
			t.Fatalf("readiness = %+v, details %v, want ready %t, janitor blocker %t",
				report.Readiness, report.Details, ready, janitorBlocks)
		}
		session.quiesces.Wait()
	}

	schedule()
	requireReadiness(false, false)
	if f.strikes(t) != 1 || f.janitor.RunScheduledPass(t.Context()) != nil {
		t.Fatal("a readiness read with no drain disturbed the held token")
	}

	if _, err := f.drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.revokeStatus.Store(http.StatusBadGateway)
	requireReadiness(false, true)
	requireReadiness(false, true)
	if f.strikes(t) != 1 {
		t.Fatal("a failed revoke cleared its strike")
	}
	f.revokeStatus.Store(http.StatusNoContent)
	requireReadiness(false, true)
	late.checks.running.Store(true)
	requireReadiness(false, true)
	late.checks.running.Store(false)
	requireReadiness(true, false)
	if f.strikes(t) != 0 {
		t.Fatal("a ready drain left a strike")
	}

	minted := f.mints.Load()
	schedule()
	if err := host.RequestJanitorPass(t.Context(), 0); !errors.Is(err, publish.ErrJanitorQuiesced) {
		t.Fatalf("requested pass under the drain = %v, want the quiesce refusal", err)
	}
	if f.mints.Load() != minted {
		t.Fatal("a pass ran after the drain reported ready")
	}

	if _, err := f.drain.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := host.RequestJanitorPass(t.Context(), time.Hour); err != nil {
		t.Fatalf("requested pass after the drain lifted = %v", err)
	}
	if f.mints.Load() != minted+1 {
		t.Fatal("canceling the drain did not resume passes")
	}
	if err := session.Close(t.Context()); err != nil || f.strikes(t) != 0 {
		t.Fatalf("close = %v with %d strikes, want the held token revoked", err, f.strikes(t))
	}
}

func TestJanitorSessionStartsUnderADrainAndLeavesNoToken(t *testing.T) {
	t.Parallel()
	f := newDrainFixture(t)
	if _, err := f.drain.Request(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := startJanitorSession(t.Context(), f.janitor, []int64{91}); err != nil {
		t.Fatal(err)
	}
	if !f.janitor.ActiveFor(91) || f.mints.Load() != 1 || f.strikes(t) != 0 || f.janitor.UnrevokedTokens() != nil {
		t.Fatalf("active %t, mints %d, strikes %d, want coverage and nothing held",
			f.janitor.ActiveFor(91), f.mints.Load(), f.strikes(t))
	}
}
