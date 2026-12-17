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
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

type fakeCordonInstall struct {
	home         string
	claudeSigned func(path string) error
	codexAsked   []bool
	codex        *cordon.PinSource
	codexSigned  error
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
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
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

func (f *fakeCordonInstall) installCodex(t *testing.T, version, body string) (path, digest string) {
	t.Helper()
	if f.codex == nil {
		f.codex = &cordon.PinSource{
			Name: "the Codex CLI", Link: filepath.Join(f.home, "bin", "codex"),
			Root:   filepath.Join(f.home, "Caskroom", "codex"),
			Signed: func(string) error { return f.codexSigned }, WatchTop: f.home,
		}
	}
	path = filepath.Join(f.codex.Root, version, "codex")
	for _, dir := range []string{filepath.Dir(path), filepath.Dir(f.codex.Link)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	execfixture.Write(t, path, []byte(body), 0o755)
	_ = os.Remove(f.codex.Link)
	if err := os.Symlink(path, f.codex.Link); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	return path, hex.EncodeToString(sum[:])
}

func (f *fakeCordonInstall) sources(codex bool) (cordon.PinSource, *cordon.PinSource, error) {
	f.codexAsked = append(f.codexAsked, codex)
	source := cordon.ClaudePinSource(f.home)
	source.Signed = func(path string) error {
		if f.claudeSigned == nil {
			return nil
		}
		return f.claudeSigned(path)
	}
	source.WatchTop = f.home
	if !codex || f.codex == nil {
		return source, nil, nil
	}
	codexSource := *f.codex
	return source, &codexSource, nil
}

func openRefreshStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "freeside.db")
	seedTemplateStore(t, dbPath)
	return storetest.Open(t, dbPath, store.Options{}), dir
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
	st, stateDir := openRefreshStore(t)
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
	if _, err := saveCordonRefresh(ctx, st, fake.sources, stateDir, proposal, nil, "cli:operator", time.Now()); err == nil ||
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
	if _, err := saveCordonRefresh(ctx, st, fake.sources, stateDir, proposal, nil, "cli:operator", time.Now()); err == nil ||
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
	saved, err := saveCordonRefresh(ctx, st, fake.sources, stateDir, proposal, nil, "cli:operator", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	settings, revision := savedCordon(t, st)
	if saved.Revision != revision || saved.Restart || settings.AgentCLI != newPath || settings.AgentCLISHA256 != newDigest ||
		settings.Projects != "/Users/run/projects" ||
		!slices.Equal(settings.ProtectedRoots, []string{"/Users/owner/.freeside-deputy"}) {
		t.Fatalf("saved %+v as revision %d, settings %+v", saved, revision, settings)
	}
	if copies, err := filepath.Glob(filepath.Join(stateDir, "cordon-tools", "*", "codex")); err != nil || len(copies) != 0 {
		t.Fatalf("a refresh without a Codex pin made Codex copies %q, %v", copies, err)
	}

	proposal, err = proposeCordonRefresh(ctx, st, fake.sources, refreshStatus(true, want))
	if err != nil || proposal.changed() || proposal.Restart || !proposal.Executes {
		t.Fatalf("refresh after the save = %+v, %v; want nothing to save", proposal, err)
	}

	appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+newPath+`","agent_cli_sha256":"`+
		newDigest+`","projects":"/Users/run/projects","codex_cli":"/opt/codex","codex_cli_sha256":"`+oldDigest+`"}`)
	_, proposal.SourceRevision = savedCordon(t, st)
	if _, err := saveCordonRefresh(ctx, st, fake.sources, stateDir, proposal, nil, "cli:operator", time.Now()); err == nil {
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
		st, _ := openRefreshStore(t)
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
		saved, err := saveCordonRefresh(ctx, st, fake.sources, t.TempDir(), proposal, status, "cli:operator", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		pause, err := daemoncompose.ReadExecutionPause(ctx, st)
		if err != nil || pause == nil || pause.State != domain.ExecutionPauseRequested ||
			saved.OwnedPause != saved.Revision+1 || !saved.Restart {
			t.Fatalf("saved %+v, pause %+v (%v); want the pause in the same write", saved, pause, err)
		}
	})

	t.Run("an owner's refresh ends an automatic update that is settling", func(t *testing.T) {
		st, fake, old := setup(t)
		digest := domain.Digest("sha256:" + strings.Repeat("d", 64))
		at := time.Now().UTC()
		_, source := savedCordon(t, st)
		adoption, err := domain.NewCordonAdoption(domain.CordonAdoptionCandidate{
			Vendor: domain.AgentVendorClaude, Prior: domain.CordonPin{Path: "/opt/claude", SHA256: strings.Repeat("e", 64)},
			ProposedPath: old.AgentCLI, ProposedSHA256: old.AgentCLISHA256,
			PolicyRevision: source, SourceRevision: source, DaemonBuild: digest,
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		adoption.State, adoption.ConfigurationDigest, adoption.ProvedAt = domain.CordonAdoptionCommitted, digest, &at
		adoption.PriorVersion, adoption.ProposedVersion = &domain.CLIVersion{Major: 1}, &domain.CLIVersion{Major: 2}
		adoption.ActivatedRevision = source
		if err := st.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.AddCordonAdoption(ctx, adoption)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		status := refreshStatus(true, old)
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := saveCordonRefresh(ctx, st, fake.sources, t.TempDir(), proposal, status, "cli:operator", at); err != nil {
			t.Fatal(err)
		}
		if err := st.Read(ctx, func(tx *store.ReadTx) error {
			_, active, err := tx.ActiveCordonAdoption(ctx)
			if active {
				t.Error("the automatic update is still active")
			}
			return err
		}); err != nil {
			t.Fatal(err)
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
			if _, err := saveCordonRefresh(ctx, st, fake.sources, t.TempDir(), proposal, status, "cli:operator", time.Now()); err == nil {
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
			if _, err := saveCordonRefresh(ctx, st, fake.sources, t.TempDir(), proposal, status, "cli:operator", time.Now()); !errors.Is(err, store.ErrUpdateDrainInForce) {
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
		saved, err := saveCordonRefresh(ctx, st, fake.sources, t.TempDir(), proposal, status, "cli:operator", time.Now())
		if err != nil || !saved.Restart || saved.OwnedPause != 0 || saved.Revision == 0 {
			t.Fatalf("saved %+v, %v; want a saved revision and a restart without a pause", saved, err)
		}
	})
}

func TestRefreshCordonRetainsTheApprovedCodexBeforeItsProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	setup := func(t *testing.T) (*store.Store, string, *fakeCordonInstall, cordon.Pins) {
		t.Helper()
		st, dir := openRefreshStore(t)
		fake := newFakeCordonInstall(t)
		agentPath, agentDigest := fake.install(t, "2.0.0", "agent build")
		oldCodex, oldDigest := fake.installCodex(t, "1.0.0", "old codex")
		appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+agentPath+`","agent_cli_sha256":"`+
			agentDigest+`","projects":"/Users/run/projects","codex_cli":"`+oldCodex+`","codex_cli_sha256":"`+oldDigest+`"}`)
		return st, dir, fake, cordon.Pins{
			AgentCLI: agentPath, AgentCLISHA256: agentDigest, CodexCLI: oldCodex, CodexCLISHA256: oldDigest,
		}
	}
	retained := func(stateDir, digest string) string {
		return filepath.Join(stateDir, "cordon-tools", digest, "codex")
	}
	requireApproved := func(t *testing.T, st *store.Store, stateDir, source, digest string) {
		t.Helper()
		if err := os.Rename(filepath.Dir(source), filepath.Dir(source)+".removed"); err != nil {
			t.Fatal(err)
		}
		settings, _ := savedCordon(t, st)
		if settings.CodexCLI != source || settings.CodexCLISHA256 != digest {
			t.Fatalf("saved Codex %q (%s), want the approved source %q (%s)",
				settings.CodexCLI, settings.CodexCLISHA256, source, digest)
		}
		body, err := os.ReadFile(retained(stateDir, digest))
		if err != nil || string(body) != "approved codex" {
			t.Fatalf("protected Codex copy = %q, %v; want the approved build", body, err)
		}
		if info, err := os.Stat(retained(stateDir, digest)); err != nil || info.Mode().Perm() != 0o500 {
			t.Fatalf("protected Codex copy mode = %v, %v; want 0500", info, err)
		}
	}

	t.Run("offline through a database alias", func(t *testing.T) {
		st, dir, fake, _ := setup(t)
		source, digest := fake.installCodex(t, "1.1.0", "approved codex")
		alias := filepath.Join(t.TempDir(), "alias.db")
		if err := os.Symlink(filepath.Join(dir, "freeside.db"), alias); err != nil {
			t.Fatal(err)
		}
		opened := ""
		openCtx := context.WithValue(ctx, directStoreOpenerKey{}, directStoreOpener(
			func(ctx context.Context, path string, opts store.Options, _ storeOpenMode) (*store.Store, error) {
				opened = path
				return store.OpenExisting(ctx, path, opts)
			}))
		var stdout bytes.Buffer
		if err := runSettingsRefreshCordonCommand(openCtx, []string{"refresh-cordon", "-db", alias, "-yes"},
			fake.sources, nil, &stdout, io.Discard); err != nil {
			t.Fatal(err)
		}
		if opened != filepath.Join(dir, "freeside.db") {
			t.Fatalf("offline refresh opened %q, want the canonical database", opened)
		}
		requireApproved(t, st, dir, source, digest)
	})

	t.Run("online into the daemon's own state directory", func(t *testing.T) {
		st, dbDir, fake, _ := setup(t)
		stateDir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		source, digest := fake.installCodex(t, "1.1.0", "approved codex")
		got, err := cordonRefreshInDaemon(ctx, st, nil, fake.sources, stateDir,
			cordonRefreshRequest{Phase: cordonRefreshDiscover})
		if err != nil {
			t.Fatal(err)
		}
		proposal := got.(cordonRefreshProposal)
		if _, err := cordonRefreshInDaemon(ctx, st, nil, fake.sources, stateDir,
			cordonRefreshRequest{Phase: cordonRefreshSave, Proposal: &proposal}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(dbDir, "cordon-tools")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("online refresh wrote beside the database: %v", err)
		}
		requireApproved(t, st, stateDir, source, digest)
	})

	t.Run("executing prod pauses after the copy", func(t *testing.T) {
		st, dir, fake, old := setup(t)
		source, digest := fake.installCodex(t, "1.1.0", "approved codex")
		status := refreshStatus(true, old)
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, status, "cli:operator", time.Now())
		if err != nil || saved.OwnedPause == 0 {
			t.Fatalf("saved %+v, %v; want the owned pause", saved, err)
		}
		requireApproved(t, st, dir, source, digest)
	})

	t.Run("a failure before commit keeps the old pin", func(t *testing.T) {
		st, dir, fake, old := setup(t)
		_, digest := fake.installCodex(t, "1.1.0", "approved codex")
		propose := func(t *testing.T) cordonRefreshProposal {
			t.Helper()
			proposal, err := proposeCordonRefresh(ctx, st, fake.sources, nil)
			if err != nil {
				t.Fatal(err)
			}
			return proposal
		}
		refused := func(t *testing.T, proposal cordonRefreshProposal, want string) {
			t.Helper()
			if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); err == nil ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("save = %v, want a refusal naming %q", err, want)
			}
			settings, revision := savedCordon(t, st)
			if pause, err := daemoncompose.ReadExecutionPause(ctx, st); err != nil || pause != nil ||
				settings.CodexCLISHA256 != old.CodexCLISHA256 {
				t.Fatalf("refused save left revision %d, Codex %s, pause %+v (%v)", revision, settings.CodexCLISHA256, pause, err)
			}
		}

		stale := propose(t)
		appendInstanceSection(t, st, domain.InstanceSectionExecutionHostLauncher, `{"socket":"/var/run/freeside/launcher.sock"}`)
		refused(t, stale, "run the refresh again")
		if _, err := os.Lstat(filepath.Join(dir, "cordon-tools")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a stale proposal made a Codex copy: %v", err)
		}

		proposal := propose(t)
		blocker := filepath.Join(dir, "cordon-tools")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t, proposal, "private copy")
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}

		if err := os.MkdirAll(filepath.Dir(retained(dir, digest)), 0o700); err != nil {
			t.Fatal(err)
		}
		execfixture.Write(t, retained(dir, digest), []byte("approved codex"), 0o500)
		fake.codexSigned = errors.New("no vendor signature")
		refused(t, proposal, "no vendor signature")
		fake.codexSigned = nil

		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
				State: domain.UpdateDrainDraining, Build: undoDrainBuild, OccurredAt: time.Now().UTC(),
			})
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(retained(dir, digest)); err != nil {
			t.Fatal(err)
		}
		refused(t, proposal, "drain")
		if body, err := os.ReadFile(retained(dir, digest)); err != nil || string(body) != "approved codex" {
			t.Fatalf("copy kept by a refused save = %q, %v; want the complete approved build", body, err)
		}
	})
}

func TestRefreshCordonRetainsTheApprovedClaudeBeforeItsProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	setup := func(t *testing.T) (*store.Store, string, *fakeCordonInstall, cordon.Pins) {
		t.Helper()
		st, dir := openRefreshStore(t)
		fake := newFakeCordonInstall(t)
		path, digest := fake.install(t, "2.0.0", "old claude")
		appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+path+`","agent_cli_sha256":"`+
			digest+`","projects":"`+fake.home+`"}`)
		return st, dir, fake, cordon.Pins{AgentCLI: path, AgentCLISHA256: digest}
	}
	requireProofRuns := func(
		t *testing.T, st *store.Store, stateDir string, fake *fakeCordonInstall, source, digest, approved string,
	) {
		t.Helper()
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
		fake.install(t, "9.9.9", "unapproved claude")
		settings, _ := savedCordon(t, st)
		if settings.AgentCLI != source || settings.AgentCLISHA256 != digest {
			t.Fatalf("saved Claude %q (%s), want the approved source %q (%s)",
				settings.AgentCLI, settings.AgentCLISHA256, source, digest)
		}
		cfg, err := cordon.NewDaemonConfig(cordon.BackendConfig{
			AgentCLI: settings.AgentCLI, AgentCLISHA256: settings.AgentCLISHA256, Projects: settings.Projects,
			StallLimit: cordon.DefaultStallLimit, EndGrace: cordon.DefaultEndGrace, EndProofTimeout: cordon.DefaultEndProofTimeout,
		}, cordon.Account{Home: fake.home, UserTemp: fake.home, UserCache: fake.home}, stateDir, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(stateDir, "cordon-tools", digest, "claude"); cfg.AgentCLI != want {
			t.Fatalf("the first proof runs %q, want the protected copy %q", cfg.AgentCLI, want)
		}
		body, err := os.ReadFile(cfg.AgentCLI)
		if err != nil || string(body) != approved {
			t.Fatalf("the first proof's Claude = %q, %v; want %q", body, err, approved)
		}
		if info, err := os.Stat(cfg.AgentCLI); err != nil || info.Mode().Perm() != 0o500 {
			t.Fatalf("protected Claude copy mode = %v, %v; want 0500", info, err)
		}
	}

	t.Run("offline through a database alias", func(t *testing.T) {
		st, dir, fake, _ := setup(t)
		source, digest := fake.install(t, "2.1.0", "approved claude")
		alias := filepath.Join(t.TempDir(), "alias.db")
		if err := os.Symlink(filepath.Join(dir, "freeside.db"), alias); err != nil {
			t.Fatal(err)
		}
		openCtx := context.WithValue(ctx, directStoreOpenerKey{}, directStoreOpener(
			func(ctx context.Context, path string, opts store.Options, _ storeOpenMode) (*store.Store, error) {
				return store.OpenExisting(ctx, path, opts)
			}))
		if err := runSettingsRefreshCordonCommand(openCtx, []string{"refresh-cordon", "-db", alias, "-yes"},
			fake.sources, nil, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		requireProofRuns(t, st, dir, fake, source, digest, "approved claude")
	})

	t.Run("online into the daemon's own state directory", func(t *testing.T) {
		st, dbDir, fake, _ := setup(t)
		stateDir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		source, digest := fake.install(t, "2.1.0", "approved claude")
		got, err := cordonRefreshInDaemon(ctx, st, nil, fake.sources, stateDir,
			cordonRefreshRequest{Phase: cordonRefreshDiscover})
		if err != nil {
			t.Fatal(err)
		}
		proposal := got.(cordonRefreshProposal)
		if _, err := cordonRefreshInDaemon(ctx, st, nil, fake.sources, stateDir,
			cordonRefreshRequest{Phase: cordonRefreshSave, Proposal: &proposal}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(dbDir, "cordon-tools")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("online refresh wrote beside the database: %v", err)
		}
		requireProofRuns(t, st, stateDir, fake, source, digest, "approved claude")
	})

	for name, installed := range map[string]struct{ version, body string }{
		"a changed path alone":   {"2.0.1", "old claude"},
		"a changed digest alone": {"2.0.0", "approved claude"},
	} {
		t.Run(name, func(t *testing.T) {
			st, dir, fake, old := setup(t)
			source, digest := fake.install(t, installed.version, installed.body)
			if (source == old.AgentCLI) == (digest == old.AgentCLISHA256) {
				t.Fatalf("installed %q (%s) over %+v, want exactly one change", source, digest, old)
			}
			status := refreshStatus(true, old)
			proposal, err := proposeCordonRefresh(ctx, st, fake.sources, status)
			if err != nil {
				t.Fatal(err)
			}
			saved, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, status, "cli:operator", time.Now())
			if err != nil || saved.OwnedPause == 0 || !saved.Restart {
				t.Fatalf("saved %+v, %v; want the owned pause and a restart to prove the pin", saved, err)
			}
			requireProofRuns(t, st, dir, fake, source, digest, installed.body)
		})
	}

	t.Run("a failure before commit keeps the old pin", func(t *testing.T) {
		st, dir, fake, old := setup(t)
		retained := func(digest string) string { return filepath.Join(dir, "cordon-tools", digest, "claude") }
		if err := os.MkdirAll(filepath.Dir(retained(old.AgentCLISHA256)), 0o700); err != nil {
			t.Fatal(err)
		}
		execfixture.Write(t, retained(old.AgentCLISHA256), []byte("old claude"), 0o500)
		_, digest := fake.install(t, "2.1.0", "approved claude")
		propose := func(t *testing.T) cordonRefreshProposal {
			t.Helper()
			proposal, err := proposeCordonRefresh(ctx, st, fake.sources, nil)
			if err != nil {
				t.Fatal(err)
			}
			return proposal
		}
		refused := func(t *testing.T, proposal cordonRefreshProposal, want string) {
			t.Helper()
			_, before := savedCordon(t, st)
			if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); err == nil ||
				!strings.Contains(err.Error(), want) {
				t.Fatalf("save = %v, want a refusal naming %q", err, want)
			}
			settings, after := savedCordon(t, st)
			if pause, err := daemoncompose.ReadExecutionPause(ctx, st); err != nil || pause != nil ||
				after != before || cordonPinsOf(settings) != old {
				t.Fatalf("refused save left revision %d (was %d), pins %+v, pause %+v (%v)",
					after, before, cordonPinsOf(settings), pause, err)
			}
			if body, err := os.ReadFile(retained(old.AgentCLISHA256)); err != nil || string(body) != "old claude" {
				t.Fatalf("working copy after a refused save = %q, %v", body, err)
			}
		}
		requireNoNewCopy := func(t *testing.T) {
			t.Helper()
			if _, err := os.Lstat(retained(digest)); err == nil {
				t.Fatal("a refused save made a Claude copy")
			}
		}

		stale := propose(t)
		appendInstanceSection(t, st, domain.InstanceSectionExecutionHostLauncher, `{"socket":"/var/run/freeside/launcher.sock"}`)
		refused(t, stale, "run the refresh again")
		requireNoNewCopy(t)

		proposal := propose(t)
		fake.install(t, "2.1.0", "replaced claude")
		refused(t, proposal, "changed after they were shown")
		fake.install(t, "2.1.0", "approved claude")
		requireNoNewCopy(t)

		blocker := filepath.Dir(retained(digest))
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t, proposal, "private copy of the agent CLI")
		if err := os.Remove(blocker); err != nil {
			t.Fatal(err)
		}

		if err := os.MkdirAll(filepath.Dir(retained(digest)), 0o700); err != nil {
			t.Fatal(err)
		}
		execfixture.Write(t, retained(digest), []byte("approved claude"), 0o500)
		fake.claudeSigned = func(string) error { return errors.New("no vendor signature") }
		refused(t, proposal, "no vendor signature")
		fake.claudeSigned = nil
		if err := os.Remove(retained(digest)); err != nil {
			t.Fatal(err)
		}

		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordUpdateDrainTransition(ctx, domain.UpdateDrainTransition{
				State: domain.UpdateDrainDraining, Build: undoDrainBuild, OccurredAt: time.Now().UTC(),
			})
		}); err != nil {
			t.Fatal(err)
		}
		refused(t, proposal, "drain")
		if body, err := os.ReadFile(retained(digest)); err != nil || string(body) != "approved claude" {
			t.Fatalf("copy kept by a refused save = %q, %v; want the complete approved build", body, err)
		}
	})

	t.Run("a kept bundle doesn't bypass the final source recheck", func(t *testing.T) {
		st, dir, fake, _ := setup(t)
		bundled := filepath.Join("bundles", "2.1.0", "claude.app", "Contents", "MacOS", "claude")
		source, digest := fake.install(t, bundled, "approved claude")
		for _, companion := range []string{"Info.plist", filepath.Join("_CodeSignature", "CodeResources")} {
			path := filepath.Join(source, "..", "..", companion)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("sealed"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		discovery, err := discoverCordonPins(fake.sources, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := discovery.RetainClaude(dir); err != nil {
			t.Fatal(err)
		}
		kept := filepath.Join(dir, "cordon-tools", digest, "claude.app", "Contents", "MacOS", "claude")
		first, err := os.Stat(kept)
		if err != nil {
			t.Fatal(err)
		}
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkedCopy := false
		fake.claudeSigned = func(path string) error {
			if path == kept {
				checkedCopy = true
				fake.install(t, "2.2.0", "newer claude")
			}
			return nil
		}
		if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); !checkedCopy ||
			err == nil || !strings.Contains(err.Error(), "changed while the build was checked") {
			t.Fatalf("save after the vendor link moved past discovery = %v, checked the kept copy: %t", err, checkedCopy)
		}
		if settings, revision := savedCordon(t, st); revision != proposal.SourceRevision || cordonPinsOf(settings) != proposal.Saved {
			t.Fatalf("a refused save wrote %+v at revision %d", cordonPinsOf(settings), revision)
		}
		fake.claudeSigned = nil
		fake.install(t, bundled, "approved claude")
		if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		if settings, _ := savedCordon(t, st); settings.AgentCLI != source || settings.AgentCLISHA256 != digest {
			t.Fatalf("saved Claude %q (%s)", settings.AgentCLI, settings.AgentCLISHA256)
		}
		if again, err := os.Stat(kept); err != nil || !os.SameFile(first, again) {
			t.Fatalf("the kept bundle was not reused: %v, %v", again, err)
		}
	})

	t.Run("both CLIs commit together or not at all", func(t *testing.T) {
		st, dir, fake, _ := setup(t)
		retainedCodex := func(digest string) string { return filepath.Join(dir, "cordon-tools", digest, "codex") }
		agent, _ := savedCordon(t, st)
		oldCodex, oldCodexDigest := fake.installCodex(t, "1.0.0", "old codex")
		appendInstanceSection(t, st, domain.InstanceSectionCordon, `{"agent_cli":"`+agent.AgentCLI+`","agent_cli_sha256":"`+
			agent.AgentCLISHA256+`","projects":"`+fake.home+`","codex_cli":"`+oldCodex+`","codex_cli_sha256":"`+oldCodexDigest+`"}`)
		source, digest := fake.install(t, "2.1.0", "approved claude")
		codexSource, codexDigest := fake.installCodex(t, "1.1.0", "approved codex")
		proposal, err := proposeCordonRefresh(ctx, st, fake.sources, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "cordon-tools"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, failing := range []struct{ digest, want string }{
			{digest, "private copy of the agent CLI"},
			{codexDigest, "private copy of the Codex CLI"},
		} {
			blocker := filepath.Join(dir, "cordon-tools", failing.digest)
			if err := os.WriteFile(blocker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); err == nil ||
				!strings.Contains(err.Error(), failing.want) {
				t.Fatalf("save = %v, want a refusal naming %q", err, failing.want)
			}
			if settings, revision := savedCordon(t, st); revision != proposal.SourceRevision || cordonPinsOf(settings) != proposal.Saved {
				t.Fatalf("a failed copy saved %+v at revision %d", cordonPinsOf(settings), revision)
			}
			if err := os.Remove(blocker); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := saveCordonRefresh(ctx, st, fake.sources, dir, proposal, nil, "cli:operator", time.Now()); err != nil {
			t.Fatal(err)
		}
		if settings, _ := savedCordon(t, st); settings.CodexCLI != codexSource || settings.CodexCLISHA256 != codexDigest {
			t.Fatalf("saved Codex %q (%s)", settings.CodexCLI, settings.CodexCLISHA256)
		}
		if body, err := os.ReadFile(retainedCodex(codexDigest)); err != nil || string(body) != "approved codex" {
			t.Fatalf("protected Codex copy = %q, %v", body, err)
		}
		requireProofRuns(t, st, dir, fake, source, digest, "approved claude")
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
