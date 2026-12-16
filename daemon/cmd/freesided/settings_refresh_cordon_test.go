package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type fakeCordonInstall struct {
	home       string
	codexAsked []bool
}

func newFakeCordonInstall(t *testing.T) *fakeCordonInstall {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCordonInstall{home: home}
	if err := os.MkdirAll(filepath.Join(f.home, ".local", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fakeCordonInstall) install(t *testing.T, version, body string) (path, digest string) {
	t.Helper()
	source := cordon.ClaudePinSource(f.home)
	path = filepath.Join(source.Root, version)
	if err := os.MkdirAll(source.Root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil { //nolint:gosec // G306: a fake CLI build must be executable
		t.Fatal(err)
	}
	_ = os.Remove(source.Link)
	if err := os.Symlink(path, source.Link); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved, hex.EncodeToString(sum[:])
}

func (f *fakeCordonInstall) sources(codex bool) (cordon.PinSource, *cordon.PinSource, error) {
	f.codexAsked = append(f.codexAsked, codex)
	source := cordon.ClaudePinSource(f.home)
	source.Signed = func(string) error { return nil }
	source.WatchTop = f.home
	return source, nil, nil
}

func openRefreshStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "freeside.db")
	seedTemplateStore(t, dbPath)
	return storetest.Open(t, dbPath, store.Options{})
}

func appendInstanceSection(t *testing.T, st *store.Store, section domain.InstanceSettingsSection, value string) {
	t.Helper()
	if err := st.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(t.Context(), domain.InstanceSettingsInput{
			Section: section, Value: json.RawMessage(value), SetBy: "cli:operator",
		}, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func savedCordon(t *testing.T, st *store.Store) (domain.CordonSettings, int) {
	t.Helper()
	var record domain.InstanceSettingsRecord
	if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		record, err = tx.InstanceSettingsRecord(t.Context())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	settings, err := cordonSection(record)
	if err != nil {
		t.Fatal(err)
	}
	return settings, record.Revision
}

func refreshStatus(executes bool, running cordon.Pins) *daemoncompose.ExecutionPauseStatus {
	return &daemoncompose.ExecutionPauseStatus{
		Executes: executes, StartedAt: time.Unix(1, 0).UTC(),
		Cordon: &daemoncompose.CordonPinStatus{Pins: running, Proof: domain.ConformanceFailed},
	}
}

func TestConfirmCordonRefreshQuotesInstalledAndSavedPaths(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	proposal := cordonRefreshProposal{
		Saved:     cordon.Pins{AgentCLI: "/tmp/old\n"},
		Installed: cordon.Pins{AgentCLI: "/tmp/new\x1b[2J"},
	}
	if err := confirmCordonRefresh(t.Context(), proposal, true, nil, &output); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "\x1b") || strings.Count(output.String(), "\n") != 2 {
		t.Fatalf("unescaped confirmation: %q", output.String())
	}
}

func TestRefreshCordonSavesOnlyTheConfirmedInstalledBuilds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openRefreshStore(t)
	fake := newFakeCordonInstall(t)
	oldPath, oldDigest := fake.install(t, "2.0.0", "old build")

	if _, err := proposeCordonRefresh(ctx, st, fake.sources, nil); err == nil ||
		!strings.Contains(err.Error(), "enrolls nothing") {
		t.Fatalf("refresh without a cordon section = %v, want a refusal that enrolls nothing", err)
	}
	appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+oldPath+`","agent_cli_sha256":"`+
		oldDigest+`","projects":"/Users/run/projects","protected_roots":["/Users/owner/.freeside-deputy"]}`)
	newPath, newDigest := fake.install(t, "2.1.0", "new build")

	proposal, err := proposeCordonRefresh(ctx, st, fake.sources, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := cordon.Pins{AgentCLI: newPath, AgentCLISHA256: newDigest}
	if proposal.Installed != want || !proposal.changed() || proposal.Restart {
		t.Fatalf("proposal %+v, want the installed build %+v and no restart without a daemon", proposal, want)
	}
	if slices.Contains(fake.codexAsked, true) {
		t.Fatal("refresh looked for a Codex CLI the settings do not configure")
	}

	appendInstanceSection(t, st, domain.InstanceSectionExecutionHostLauncher, `{"socket":"/var/run/freeside/launcher.sock"}`)
	_, before := savedCordon(t, st)
	if _, err := saveCordonRefresh(ctx, st, fake.sources, proposal, nil, "cli:operator", time.Now()); err == nil ||
		!strings.Contains(err.Error(), "run the refresh again") {
		t.Fatalf("save over a concurrent settings change = %v, want a refusal", err)
	}
	if settings, after := savedCordon(t, st); after != before || settings.AgentCLI != oldPath {
		t.Fatalf("refused save wrote revision %d (was %d), agent CLI %s", after, before, settings.AgentCLI)
	}

	proposal, err = proposeCordonRefresh(ctx, st, fake.sources, nil)
	if err != nil {
		t.Fatal(err)
	}
	fake.install(t, "2.2.0", "newer build")
	if _, err := saveCordonRefresh(ctx, st, fake.sources, proposal, nil, "cli:operator", time.Now()); err == nil ||
		!strings.Contains(err.Error(), "changed after they were shown") {
		t.Fatalf("save after the install moved = %v, want a refusal", err)
	}
	if _, after := savedCordon(t, st); after != before {
		t.Fatalf("refused save wrote revision %d (was %d)", after, before)
	}

	newPath, newDigest = fake.install(t, "2.1.0", "new build")
	proposal, err = proposeCordonRefresh(ctx, st, fake.sources, nil)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := saveCordonRefresh(ctx, st, fake.sources, proposal, nil, "cli:operator", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	settings, revision := savedCordon(t, st)
	if saved.Revision != revision || saved.Restart || settings.AgentCLI != newPath || settings.AgentCLISHA256 != newDigest ||
		settings.Projects != "/Users/run/projects" ||
		!slices.Equal(settings.ProtectedRoots, []string{"/Users/owner/.freeside-deputy"}) {
		t.Fatalf("saved %+v as revision %d, settings %+v", saved, revision, settings)
	}

	proposal, err = proposeCordonRefresh(ctx, st, fake.sources, refreshStatus(true, want))
	if err != nil || proposal.changed() || proposal.Restart || !proposal.Executes {
		t.Fatalf("refresh after the save = %+v, %v; want nothing to save", proposal, err)
	}

	appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+newPath+`","agent_cli_sha256":"`+
		newDigest+`","projects":"/Users/run/projects","codex_cli":"/opt/codex","codex_cli_sha256":"`+oldDigest+`"}`)
	_, proposal.SourceRevision = savedCordon(t, st)
	if _, err := saveCordonRefresh(ctx, st, fake.sources, proposal, nil, "cli:operator", time.Now()); err == nil {
		t.Fatal("a proposal omitting the configured Codex pin succeeded")
	}
	if got, rev := savedCordon(t, st); rev != proposal.SourceRevision || got.CodexCLI != "/opt/codex" {
		t.Fatalf("refused proposal changed the configured Codex pin at revision %d", rev)
	}
}

func TestRefreshCordonPausesProdInTheSaveWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	setup := func(t *testing.T) (*store.Store, *fakeCordonInstall, cordon.Pins) {
		st := openRefreshStore(t)
		fake := newFakeCordonInstall(t)
		oldPath, oldDigest := fake.install(t, "2.0.0", "old build")
		appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+oldPath+`","agent_cli_sha256":"`+
			oldDigest+`","projects":"/Users/run/projects"}`)
		fake.install(t, "2.1.0", "new build")
		return st, fake, cordon.Pins{AgentCLI: oldPath, AgentCLISHA256: oldDigest}
	}

	t.Run("executing prod pauses with the save", func(t *testing.T) {
		st, fake, old := setup(t)
		status := refreshStatus(true, old)
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
		if err != nil || !proposal.Restart {
			t.Fatalf("proposal %+v, %v; want a restart", proposal, err)
		}
		saved, err := saveCordonRefresh(ctx, st, fake.sources, proposal, status, "cli:operator", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		pause, err := daemoncompose.ReadExecutionPause(ctx, st)
		if err != nil || pause == nil || pause.State != domain.ExecutionPauseRequested ||
			saved.OwnedPause != saved.Revision+1 || !saved.Restart {
			t.Fatalf("saved %+v, pause %+v (%v); want the pause in the same write", saved, pause, err)
		}
	})

	t.Run("a pause it did not take saves nothing", func(t *testing.T) {
		for _, executes := range []bool{true, false} {
			st, fake, old := setup(t)
			if err := daemoncompose.RequestExecutionPause(ctx, st, "cli:deputy", time.Now()); err != nil {
				t.Fatal(err)
			}
			_, before := savedCordon(t, st)
			status := refreshStatus(executes, old)
			proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := saveCordonRefresh(ctx, st, fake.sources, proposal, status, "cli:operator", time.Now()); err == nil {
				t.Fatalf("executes %t: save under another pause succeeded", executes)
			}
			if settings, after := savedCordon(t, st); after != before || settings.AgentCLI != old.AgentCLI {
				t.Fatalf("executes %t: refused save wrote revision %d (was %d)", executes, after, before)
			}
		}
	})

	t.Run("a drain prevents driverless and offline saves", func(t *testing.T) {
		st, fake, old := setup(t)
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
				State: domain.UpdateDrainDraining, Build: undoDrainBuild, OccurredAt: time.Now().UTC(),
			})
		}); err != nil {
			t.Fatal(err)
		}
		for _, status := range []*daemoncompose.ExecutionPauseStatus{nil, refreshStatus(false, old)} {
			proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := saveCordonRefresh(ctx, st, fake.sources, proposal, status, "cli:operator", time.Now()); !errors.Is(err, store.ErrUpdateDrainInForce) {
				t.Fatalf("save under an update drain = %v", err)
			}
			if _, rev := savedCordon(t, st); rev != proposal.SourceRevision {
				t.Fatalf("save under an update drain advanced the settings to revision %d", rev)
			}
		}
	})

	t.Run("prod without execution saves and restarts without a pause", func(t *testing.T) {
		st, fake, old := setup(t)
		status := refreshStatus(false, old)
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := saveCordonRefresh(ctx, st, fake.sources, proposal, status, "cli:operator", time.Now())
		if err != nil || !saved.Restart || saved.OwnedPause != 0 || saved.Revision == 0 {
			t.Fatalf("saved %+v, %v; want a saved revision and a restart without a pause", saved, err)
		}
	})
}

type scriptedPauseRoute struct {
	statuses []daemoncompose.ExecutionPauseStatus
	last     daemoncompose.ExecutionPauseStatus
	resumed  *int
	cancel   func()
}

func (s *scriptedPauseRoute) call(
	_ context.Context, _ string, cfg executionPauseCommandConfig,
) (daemoncompose.ExecutionPauseStatus, error) {
	if cfg.Action == executionPauseResume {
		if s.last.Checking {
			return daemoncompose.ExecutionPauseStatus{}, errors.New("start checks are running")
		}
		s.resumed = cfg.OwnedPause
		return daemoncompose.ExecutionPauseStatus{StartedAt: time.Unix(2, 0).UTC(), Restarting: true}, nil
	}
	if len(s.statuses) == 0 {
		if s.cancel != nil {
			s.cancel()
		}
		return daemoncompose.ExecutionPauseStatus{}, errors.New("prod is not answering")
	}
	s.last = s.statuses[0]
	s.statuses = s.statuses[1:]
	return s.last, nil
}

func TestRefreshCordonFollowsTheRestartToTheNewProof(t *testing.T) {
	t.Parallel()
	saved := cordon.Pins{AgentCLI: "/home/.local/share/claude/versions/2.1.0", AgentCLISHA256: strings.Repeat("b", 64)}
	requested := &domain.ExecutionPauseSettings{State: domain.ExecutionPauseRequested}
	released := &domain.ExecutionPauseSettings{State: domain.ExecutionPauseReleased}
	paused := daemoncompose.ExecutionPauseStatus{Pause: released, StartedAt: time.Unix(2, 0).UTC()}
	restarted := func(pins cordon.Pins, proof domain.ConformanceOutcome) daemoncompose.ExecutionPauseStatus {
		return daemoncompose.ExecutionPauseStatus{
			Executes: true, StartedAt: time.Unix(3, 0).UTC(),
			Cordon: &daemoncompose.CordonPinStatus{Pins: pins, Proof: proof},
		}
	}
	follow := func(t *testing.T, route *scriptedPauseRoute) (cordonRefreshReport, error) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		route.cancel = cancel
		var stderr bytes.Buffer
		f := cordonRefreshFollower{call: route.call, dbPath: "/db", interval: time.Millisecond, stderr: &stderr}
		return f.follow(ctx, cordonRefreshSaved{Revision: 7, OwnedPause: 8, Restart: true},
			cordonRefreshReport{SavedRevision: 7, Pins: saved})
	}

	follower := cordonRefreshFollower{
		stderr: io.Discard,
		call: func(_ context.Context, _ string, cfg executionPauseCommandConfig) (daemoncompose.ExecutionPauseStatus, error) {
			if cfg.Action != executionPauseResume {
				t.Fatal("waited for another restart after prod already started executing")
			}
			return restarted(saved, domain.ConformancePassed), nil
		},
	}
	current, err := follower.follow(t.Context(), cordonRefreshSaved{Restart: true}, cordonRefreshReport{Pins: saved})
	if err != nil || !current.Executes || !current.Restarted || current.Proof != "passed" {
		t.Fatalf("concurrent restart = %+v, %v", current, err)
	}

	route := &scriptedPauseRoute{statuses: []daemoncompose.ExecutionPauseStatus{
		{Pause: requested, Executes: true, StartedAt: time.Unix(1, 0).UTC()},
		{Pause: released, StartedAt: time.Unix(2, 0).UTC(), Checking: true},
		paused,
		{StartedAt: time.Unix(3, 0).UTC(), Checking: true},
		restarted(saved, domain.ConformancePassed),
	}}
	report, err := follow(t, route)
	if err != nil || route.resumed == nil || *route.resumed != 8 || !report.Restarted || report.Proof != "passed" {
		t.Fatalf("report %+v, %v, resumed %v; want the owned pause resumed and the new pass", report, err, route.resumed)
	}

	route = &scriptedPauseRoute{statuses: []daemoncompose.ExecutionPauseStatus{
		paused, restarted(saved, domain.ConformanceFailed),
	}}
	if report, err = follow(t, route); err != nil || report.Proof != "failed" || !strings.Contains(report.Next, "held") {
		t.Fatalf("report %+v, %v; want the failed proof and its held work", report, err)
	}

	route = &scriptedPauseRoute{statuses: []daemoncompose.ExecutionPauseStatus{
		paused, restarted(cordon.Pins{AgentCLI: "/other", AgentCLISHA256: strings.Repeat("c", 64)}, domain.ConformancePassed),
	}}
	if _, err = follow(t, route); err == nil || !strings.Contains(err.Error(), "other pins") {
		t.Fatalf("restart onto other pins = %v, want a refusal", err)
	}

	route = &scriptedPauseRoute{statuses: []daemoncompose.ExecutionPauseStatus{
		{Pause: requested, Executes: true, StartedAt: time.Unix(1, 0).UTC()},
	}}
	if _, err = follow(t, route); err == nil || route.resumed != nil ||
		!strings.Contains(err.Error(), "freesided execution resume -db /db") {
		t.Fatalf("interrupted wait = %v, resumed %v; want recovery and no resume", err, route.resumed)
	}
}
