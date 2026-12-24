package daemoncompose

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var (
	adoptionBuild  = domain.Digest("sha256:" + strings.Repeat("d", 64))
	adoptionConfig = domain.Digest("sha256:" + strings.Repeat("c", 64))
	bothVendors    = []domain.AgentVendor{domain.AgentVendorClaude, domain.AgentVendorCodex}
)

type adoptionHost struct {
	t        *testing.T
	store    *store.Store
	state    string
	now      time.Time
	sources  map[domain.AgentVendor]cordon.PinSource
	running  cordon.Pins
	failure  error
	blockers []domain.RestartBlocker
	config   domain.Digest
	proving  func(context.Context) error
	proofs   []domain.CordonSettings
	versions int
	confirms func() (bool, error)
	restarts int
	reported map[domain.AgentVendor]domain.CLIVersion
	worker   *cordonAdoptionWorker
}

func newAdoptionHost(t *testing.T, adopt ...domain.AgentVendor) *adoptionHost {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &adoptionHost{
		t: t, store: openPauseStore(t), state: filepath.Join(home, "state"), now: pauseEpoch, config: adoptionConfig,
		sources:  map[domain.AgentVendor]cordon.PinSource{},
		reported: map[domain.AgentVendor]domain.CLIVersion{},
		proving:  func(context.Context) error { return nil },
		confirms: func() (bool, error) { return true, nil },
	}
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := domain.CordonSettings{Projects: "/projects", AdoptVendorUpdates: adopt}
	for _, vendor := range bothVendors {
		root := filepath.Join(home, string(vendor))
		h.sources[vendor] = cordon.PinSource{
			Name: string(vendor), Link: filepath.Join(home, "bin", string(vendor)), Root: root, WatchTop: home,
			Signed: func(path string) error {
				if body, err := os.ReadFile(path); err != nil || !strings.Contains(string(body), "signed") { //nolint:gosec // G304: the test's own build
					return errors.New("wrong team")
				}
				return nil
			},
		}
		h.install(vendor, "first", "signed 2.1.3")
		installed, err := cordon.FindInstalledBuild(vendor, h.sources[vendor])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := installed.Retain(h.state); err != nil {
			t.Fatal(err)
		}
		settings = settings.WithPin(vendor, installed.Pin)
	}
	h.save(settings, "cli:owner")
	h.restart()
	return h
}

func (h *adoptionHost) install(vendor domain.AgentVendor, dir, body string) {
	h.t.Helper()
	source := h.sources[vendor]
	build := filepath.Join(source.Root, dir, string(vendor))
	for _, made := range []string{filepath.Dir(build), filepath.Dir(source.Link)} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	execfixture.Write(h.t, build, []byte(body), 0o700)
	if err := os.Remove(source.Link); err != nil && !errors.Is(err, os.ErrNotExist) {
		h.t.Fatal(err)
	}
	if err := os.Symlink(build, source.Link); err != nil {
		h.t.Fatal(err)
	}
}

func (h *adoptionHost) uninstall(vendor domain.AgentVendor, dir string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.sources[vendor].Root, dir, string(vendor))); err != nil {
		h.t.Fatal(err)
	}
}

func (h *adoptionHost) save(settings domain.CordonSettings, by string) {
	h.t.Helper()
	value, err := json.Marshal(settings)
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(func(tx *store.WriteTx) error {
		_, err := tx.AppendInstanceSettingsRevision(h.t.Context(), domain.InstanceSettingsInput{
			Section: domain.InstanceSectionCordon, Value: value, SetBy: by,
		}, h.now)
		return err
	})
}

func (h *adoptionHost) write(fn func(*store.WriteTx) error) {
	h.t.Helper()
	if err := h.store.Write(h.t.Context(), fn); err != nil {
		h.t.Fatal(err)
	}
}

func (h *adoptionHost) saved() domain.CordonSettings {
	h.t.Helper()
	var policy domain.CordonAdoptionPolicy
	if err := h.store.Read(h.t.Context(), func(tx *store.ReadTx) (err error) {
		policy, _, err = tx.CordonAdoptionPolicy(h.t.Context())
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return policy.Settings
}

func (h *adoptionHost) attempts() []domain.CordonAdoption {
	h.t.Helper()
	var adoptions []domain.CordonAdoption
	if err := h.store.Read(h.t.Context(), func(tx *store.ReadTx) (err error) {
		adoptions, err = tx.CordonAdoptions(h.t.Context())
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return adoptions
}

func (h *adoptionHost) restart() {
	settings := h.saved()
	h.running = cordon.Pins{
		AgentCLI: settings.AgentCLI, AgentCLISHA256: settings.AgentCLISHA256,
		CodexCLI: settings.CodexCLI, CodexCLISHA256: settings.CodexCLISHA256,
	}
	h.start()
}

func (h *adoptionHost) start() {
	h.worker = &cordonAdoptionWorker{
		store: h.store, stateDir: h.state, build: adoptionBuild, started: h.now, running: &h.running, failure: h.failure,
		readiness: func(context.Context) (signet.RestartReadinessResponse, error) {
			return signet.RestartReadinessResponse{Blockers: h.blockers}, nil
		},
		work: engine.NewRunningWork(), restart: func() { h.restarts++ }, now: func() time.Time { return h.now },
		logger: slog.New(slog.DiscardHandler),
		tools: cordonAdoptionTools{
			source: func(vendor domain.AgentVendor) (cordon.PinSource, error) { return h.sources[vendor], nil },
			version: func(_ context.Context, kept cordon.RetainedCLI) (domain.CLIVersion, error) {
				h.versions++
				if err := kept.Authenticate(); err != nil {
					h.t.Errorf("ran an unauthenticated build: %v", err)
				}
				body, err := os.ReadFile(kept.Path)
				if err != nil {
					return domain.CLIVersion{}, err
				}
				text := strings.TrimPrefix(string(body), "signed ")
				if strings.Contains(text, "-") {
					return domain.CLIVersion{}, cordon.ErrPrerelease
				}
				version, err := domain.ParseCLIVersion(strings.Fields(text)[0])
				if err != nil {
					return version, cordon.ErrVersionUnreadable
				}
				return version, nil
			},
			prove: func(ctx context.Context, settings domain.CordonSettings, _ cordon.RetainedCLI) (domain.Digest, error) {
				h.proofs = append(h.proofs, settings)
				return h.config, h.proving(ctx)
			},
			configuration: func(domain.CordonSettings) (domain.Digest, error) { return h.config, nil },
			confirm:       func(context.Context, time.Time) (bool, error) { return h.confirms() },
		},
	}
	h.worker.tools.report = func(vendor domain.AgentVendor, version domain.CLIVersion) {
		h.reported[vendor] = version
		h.versions--
	}
	if h.failure != nil {
		h.worker.running = nil
	}
}

func (h *adoptionHost) launchedCLI(vendor domain.AgentVendor) string {
	h.t.Helper()
	home := filepath.Dir(h.state)
	for _, dir := range []string{"projects", "temp", "cache"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	settings := h.saved()
	settings.Projects = filepath.Join(home, "projects")
	config, err := cordon.NewDaemonConfig(newCordonBackendConfig(&settings), cordon.Account{
		Home: home, UserTemp: filepath.Join(home, "temp"), UserCache: filepath.Join(home, "cache"),
	}, h.state, nil, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	path := config.AgentCLI
	if vendor == domain.AgentVendorCodex {
		path = config.CodexCLI
	}
	body, err := os.ReadFile(path) //nolint:gosec // G304: the fixture's own retained build
	if err != nil {
		h.t.Fatal(err)
	}
	return string(body)
}

func (h *adoptionHost) step() (restart bool) {
	h.t.Helper()
	restart, err := h.worker.step(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return restart
}

func (h *adoptionHost) requireEnd(state domain.CordonAdoptionState, reason domain.CordonAdoptionReason) domain.CordonAdoption {
	h.t.Helper()
	attempts := h.attempts()
	if len(attempts) == 0 {
		h.t.Fatalf("no attempt, want %s/%s", state, reason)
	}
	last := attempts[len(attempts)-1]
	if last.State != state || last.Reason != reason {
		h.t.Fatalf("attempt = %s/%s (%s), want %s/%s", last.State, last.Reason, last.Detail, state, reason)
	}
	return last
}

func (h *adoptionHost) requireNewWork(want error) {
	h.t.Helper()
	if err := h.store.Read(h.t.Context(), func(tx *store.ReadTx) error {
		return tx.RequireNewWorkOpen(h.t.Context())
	}); !errors.Is(err, want) {
		h.t.Fatalf("new work = %v, want %v", err, want)
	}
}

func (h *adoptionHost) recordLaunchProof(launch cordonedLaunchProof) {
	h.t.Helper()
	if err := RecordObservedAdapterConformance(h.t.Context(), h.store, launch.proof,
		provesEverything(h.t, launch), nil, h.now); err != nil {
		h.t.Fatal(err)
	}
}

func (h *adoptionHost) requireStandingLaunches(want int) {
	h.t.Helper()
	if standing, err := standingLaunchProofs(h.t.Context(), h.store); err != nil || len(standing) != want {
		h.t.Fatalf("%d launch proofs stand (%v), want %d", len(standing), err, want)
	}
}

func (h *adoptionHost) requireNoCards() {
	h.t.Helper()
	if err := h.store.Read(h.t.Context(), func(tx *store.ReadTx) error {
		items, err := tx.ListAttentionItems(h.t.Context())
		if len(items) != 0 {
			h.t.Errorf("%d attention items, want none", len(items))
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

func TestAProvedVendorUpdateSwitchesWithoutAnOperator(t *testing.T) {
	t.Parallel()
	for _, vendor := range bothVendors {
		t.Run(string(vendor), func(t *testing.T) {
			t.Parallel()
			h := newAdoptionHost(t, vendor)
			before := h.saved()
			if h.step() || len(h.attempts()) != 0 {
				t.Fatal("the pinned build started an attempt")
			}
			for _, updated := range bothVendors {
				h.install(updated, "second", "signed 2.1.4")
			}
			h.proving = func(context.Context) error {
				return os.WriteFile(filepath.Join(filepath.Dir(h.state), ".claude.json"), []byte("{}"), 0o600)
			}
			h.uninstall(vendor, "first")
			h.now = h.now.Add(cordonAdoptionScanInterval)
			h.blockers = []domain.RestartBlocker{{Kind: domain.RestartBlockerProbe}}
			for range 2 {
				if h.step() {
					t.Fatal("restarted over running work")
				}
			}
			h.requireEnd(domain.CordonAdoptionDraining, "")
			h.requireNewWork(store.ErrCordonAdoptionInForce)
			if h.saved().Pin(vendor) != before.Pin(vendor) {
				t.Fatal("the pin moved before running work finished")
			}
			h.blockers = nil
			if !h.step() {
				t.Fatal("an idle daemon didn't restart into the proved build")
			}
			after := h.saved()
			if want := before.WithPin(vendor, after.Pin(vendor)); after.Pin(vendor) == before.Pin(vendor) ||
				len(h.proofs) != 1 || want.Pin(domain.AgentVendorClaude) != h.proofs[0].Pin(domain.AgentVendorClaude) ||
				want.Pin(domain.AgentVendorCodex) != h.proofs[0].Pin(domain.AgentVendorCodex) {
				t.Fatalf("saved pins %+v after proving %+v, want only %s changed", after, h.proofs, vendor)
			}
			h.restart()
			h.uninstall(vendor, "second")
			if launched := h.launchedCLI(vendor); launched != "signed 2.1.4" {
				t.Fatalf("the next launch runs %q, want the proved build", launched)
			}
			if h.step() {
				t.Fatal("restarted again")
			}
			h.step()
			if version := h.reported[vendor]; version.String() != "2.1.4" {
				t.Errorf("the status shows %s %s running, want 2.1.4", vendor, version)
			}
			h.requireEnd(domain.CordonAdoptionServing, "")
			h.requireNewWork(nil)
			h.now = h.now.Add(cordonAdoptionScanInterval)
			if h.step() || len(h.attempts()) != 1 || len(h.proofs) != 1 {
				t.Fatalf("%d attempts and %d proofs, want one of each", len(h.attempts()), len(h.proofs))
			}
			status, err := readCordonAdoptionStatus(t.Context(), h.store)
			if err != nil || status == nil || status.HoldsNewWork || status.Policy.SetBy != "cli:owner" || status.Policy.Revision != 1 ||
				len(status.Attempts) != 1 || status.Attempts[0].ProposedVersion.String() != "2.1.4" {
				t.Errorf("status = %+v, %v; want the owner's policy and one serving attempt", status, err)
			}
			h.requireNoCards()
		})
	}
}

func TestUpdatesWithoutTheOwnersPolicyChangeNothing(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t)
	for _, vendor := range bothVendors {
		h.install(vendor, "second", "signed 2.1.4")
	}
	if h.step() || len(h.attempts()) != 0 || h.versions != 0 {
		t.Errorf("%d attempts and %d version probes, want none", len(h.attempts()), h.versions)
	}
	if status, err := readCordonAdoptionStatus(t.Context(), h.store); err != nil || status != nil {
		t.Errorf("status = %+v, %v; want none", status, err)
	}
}

func TestAnIneligibleBuildIsRejectedOnceAcrossRestarts(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dir, body string
		reason    domain.CordonAdoptionReason
		versions  int
	}{
		"another signer":        {"9.9.9", "2.1.4", domain.CordonAdoptionSignatureRefused, 0},
		"an older release":      {"9.9.9", "signed 2.1.2", domain.CordonAdoptionNotNewer, 2},
		"the same version":      {"9.9.9", "signed 2.1.3 rebuilt", domain.CordonAdoptionNotNewer, 2},
		"a prerelease":          {"9.9.9", "signed 2.1.4-beta.1", domain.CordonAdoptionPrerelease, 2},
		"an unreadable version": {"9.9.9", "signed nightly", domain.CordonAdoptionVersionUnreadable, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newAdoptionHost(t, domain.AgentVendorCodex)
			before := h.saved()
			h.install(domain.AgentVendorCodex, tc.dir, tc.body)
			for range 3 {
				if h.step() {
					t.Fatal("restarted")
				}
				h.requireEnd(domain.CordonAdoptionRejected, tc.reason)
				h.now = h.now.Add(24 * time.Hour)
				h.restart()
			}
			if len(h.attempts()) != 1 || len(h.proofs) != 0 || h.versions != tc.versions {
				t.Errorf("%d attempts, %d proofs, %d version probes; want 1, 0, %d",
					len(h.attempts()), len(h.proofs), h.versions, tc.versions)
			}
			if h.saved().Pin(domain.AgentVendorCodex) != before.Pin(domain.AgentVendorCodex) {
				t.Error("the pin moved")
			}
			h.requireNewWork(nil)
			h.requireNoCards()
		})
	}
}

func TestARolledBackPinKeepsTheAcceptedVersionFloor(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t, domain.AgentVendorClaude)
	first := h.saved()
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.6")
	h.step()
	h.step()
	h.restart()
	h.step()
	h.requireEnd(domain.CordonAdoptionServing, "")
	h.save(first, "cli:owner")
	h.restart()
	h.install(domain.AgentVendorClaude, "third", "signed 2.1.5")
	h.step()
	h.requireEnd(domain.CordonAdoptionRejected, domain.CordonAdoptionNotNewer)
}

func TestABuildTheHostMovedOffIsNeverAdoptedAgain(t *testing.T) {
	t.Parallel()
	const vendor = domain.AgentVendorClaude
	rolledBack := func(h *adoptionHost, earlier domain.CordonPin) {
		h.save(h.saved().WithPin(vendor, earlier), "cli:owner")
		h.restart()
	}
	for name, host := range map[string]func(*testing.T) *adoptionHost{
		"while it was being confirmed": func(t *testing.T) *adoptionHost {
			h := committedHost(t)
			h.restart()
			rolledBack(h, h.attempts()[0].Prior)
			h.step()
			h.requireEnd(domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged)
			return h
		},
		"after the daemon went back": func(t *testing.T) *adoptionHost {
			h := committedHost(t)
			h.restart()
			h.confirms = func() (bool, error) {
				return false, adoptionFailure(domain.CordonAdoptionConformanceFailed, "the pass failed")
			}
			h.step()
			h.restart()
			h.confirms = func() (bool, error) { return true, nil }
			h.step()
			h.requireEnd(domain.CordonAdoptionRestored, domain.CordonAdoptionServingUnproved)
			rolledBack(h, h.attempts()[0].Prior)
			return h
		},
		"after the owner pinned it by hand": func(t *testing.T) *adoptionHost {
			h := newAdoptionHost(t, vendor)
			first := h.saved().Pin(vendor)
			h.install(vendor, "second", "signed 2.1.4")
			second, err := cordon.FindInstalledBuild(vendor, h.sources[vendor])
			if err != nil {
				t.Fatal(err)
			}
			h.save(h.saved().WithPin(vendor, second.Pin), "cli:owner")
			rolledBack(h, first)
			return h
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := host(t)
			earlier, proofs := h.saved().Pin(vendor), len(h.proofs)
			h.now = h.now.Add(cordonAdoptionScanInterval)
			h.step()
			h.requireEnd(domain.CordonAdoptionRejected, domain.CordonAdoptionMovedOff)
			h.requireNewWork(nil)
			if h.saved().Pin(vendor) != earlier || len(h.proofs) != proofs {
				t.Fatalf("pin %v after %d more proofs, want the owner's %v and none", h.saved().Pin(vendor), len(h.proofs)-proofs, earlier)
			}
			h.install(vendor, "third", "signed 2.1.5")
			h.now = h.now.Add(cordonAdoptionScanInterval)
			h.step()
			h.requireEnd(domain.CordonAdoptionDraining, "")
		})
	}
}

func TestAFailedProofBacksOffAndThenStops(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t, domain.AgentVendorClaude)
	h.proving = func(context.Context) error {
		return adoptionFailure(domain.CordonAdoptionLaunchProofFailed, "the review launch fell short")
	}
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
	for try, wait := range []time.Duration{cordonAdoptionFirstProofWait, cordonAdoptionLongestRetry} {
		h.step()
		last := h.requireEnd(domain.CordonAdoptionDeferred, domain.CordonAdoptionLaunchProofFailed)
		if !last.RetryAt.Equal(h.now.Add(wait)) {
			t.Fatalf("try %d retries at %s, want after %s", try+1, last.RetryAt, wait)
		}
		h.restart()
		h.now = h.now.Add(wait - time.Second)
		h.step()
		if len(h.proofs) != try+1 {
			t.Fatalf("proved %d times before the retry was due, want %d", len(h.proofs), try+1)
		}
		h.now = h.now.Add(cordonAdoptionScanInterval)
	}
	h.step()
	h.requireEnd(domain.CordonAdoptionRejected, domain.CordonAdoptionLaunchProofFailed)
	h.now = h.now.Add(7 * 24 * time.Hour)
	h.step()
	if len(h.proofs) != cordonAdoptionProofAttempts || len(h.attempts()) != 1 {
		t.Errorf("%d proofs in %d attempts, want %d in 1", len(h.proofs), len(h.attempts()), cordonAdoptionProofAttempts)
	}
	h.requireNewWork(nil)
	h.requireNoCards()
}

func TestAnythingThatMovesBeforeTheSaveEndsTheAttempt(t *testing.T) {
	t.Parallel()
	changes := map[string]struct {
		change func(*adoptionHost)
		state  domain.CordonAdoptionState
		reason domain.CordonAdoptionReason
	}{
		"the owner turns it off": {func(h *adoptionHost) {
			settings := h.saved()
			settings.AdoptVendorUpdates = nil
			h.save(settings, "cli:owner")
		}, domain.CordonAdoptionCanceled, domain.CordonAdoptionRevoked},
		"the owner pins another build": {func(h *adoptionHost) {
			h.save(h.saved().WithPin(domain.AgentVendorClaude,
				domain.CordonPin{Path: "/opt/claude", SHA256: strings.Repeat("e", 64)}), "cli:owner")
		}, domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged},
		"the owner clears the cordon": {func(h *adoptionHost) {
			h.write(func(tx *store.WriteTx) error {
				_, err := tx.AppendInstanceSettingsRevision(h.t.Context(), domain.InstanceSettingsInput{
					Section: domain.InstanceSectionCordon, SetBy: "cli:owner",
				}, h.now)
				return err
			})
		}, domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged},
		"an operator pauses": {func(h *adoptionHost) {
			if err := RequestExecutionPause(h.t.Context(), h.store, "cli:operator", h.now); err != nil {
				h.t.Fatal(err)
			}
		}, domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl},
		"an app update drains": {func(h *adoptionHost) {
			h.write(func(tx *store.WriteTx) error {
				return tx.RecordUpdateDrainTransition(h.t.Context(), domain.UpdateDrainTransition{
					State: domain.UpdateDrainDraining, Build: adoptionBuild, OccurredAt: h.now,
				})
			})
		}, domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl},
		"unattended work stops": {func(h *adoptionHost) {
			posture := domain.HealthPostureBlocking
			item, itemErr := domain.NewAttentionItem(domain.AttentionItemInput{
				ID: "stop-item", ProjectID: "proj-1", Subject: domain.Subject{Type: domain.SubjectSystem, ID: "daemon"},
				Type: domain.AttentionSystemHealth, Priority: domain.PriorityNormal, Reason: "stop", ItemVersion: 1,
				RequestedDecision: []domain.Action{domain.ActionStopUnattended}, Posture: &posture,
				InterruptionClass: domain.InterruptionExceptional, Status: domain.StatusOpen,
			}, nil)
			command, commandErr := domain.NewCommand(domain.CommandInput{
				CommandID: "stop-1", DeviceID: "device-1", ItemID: "stop-item", ItemVersion: 1, Action: domain.ActionStopUnattended,
			})
			if err := errors.Join(itemErr, commandErr); err != nil {
				h.t.Fatal(err)
			}
			h.write(func(tx *store.WriteTx) error {
				return errors.Join(tx.PutAttentionItem(h.t.Context(), item), tx.PutCommand(h.t.Context(), command),
					tx.RecordUnattendedOperationTransition(h.t.Context(), domain.UnattendedOperationTransition{
						State: domain.UnattendedStopped, CommandID: &command.CommandID, Reason: "stopped", OccurredAt: h.now,
					}))
			})
		}, domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl},
	}
	for name, tc := range changes {
		for _, during := range []domain.CordonAdoptionState{domain.CordonAdoptionProving, domain.CordonAdoptionDraining} {
			t.Run(name+" while "+string(during), func(t *testing.T) {
				t.Parallel()
				h := newAdoptionHost(t, domain.AgentVendorClaude)
				if during == domain.CordonAdoptionProving {
					h.proving = func(context.Context) error { tc.change(h); return nil }
				}
				h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
				h.step()
				if during == domain.CordonAdoptionDraining {
					h.requireEnd(domain.CordonAdoptionDraining, "")
					tc.change(h)
					h.step()
				}
				last := h.requireEnd(tc.state, tc.reason)
				if last.ActivatedRevision != 0 || h.saved().Pin(domain.AgentVendorClaude) == last.Proposed() {
					t.Error("the candidate's pin was saved")
				}
				blocked := func() (blocked error) {
					if err := h.store.Read(t.Context(), func(tx *store.ReadTx) (err error) {
						blocked, err = cordonAdoptionBlocked(t.Context(), tx)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					return blocked
				}
				if (blocked() != nil) != (tc.reason == domain.CordonAdoptionOtherControl) {
					t.Errorf("control = %v; another control must stay as it was", blocked())
				}
			})
		}
	}
}

func TestASwitchRechecksTheBuildAndTheHostBeforeSaving(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*adoptionHost)
		reason domain.CordonAdoptionReason
	}{
		"the vendor link moved": {func(h *adoptionHost) {
			h.install(domain.AgentVendorClaude, "third", "signed 2.1.5")
		}, domain.CordonAdoptionBuildChanged},
		"the private copy changed": {func(h *adoptionHost) {
			path := h.worker.pending.kept.Path
			if err := errors.Join(os.Chmod(path, 0o700), os.WriteFile(path, []byte("signed 9.9.9"), 0o700)); err != nil { //nolint:gosec // G302,G306: the test replaces its own executable
				h.t.Fatal(err)
			}
		}, domain.CordonAdoptionBuildChanged},
		"the host configuration changed": {func(h *adoptionHost) { h.config = adoptionBuild }, domain.CordonAdoptionProofExpired},
		"the proof aged out": {func(h *adoptionHost) {
			h.now = h.now.Add(cordonAdoptionProofAge + time.Second)
		}, domain.CordonAdoptionProofExpired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newAdoptionHost(t, domain.AgentVendorClaude)
			h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
			h.step()
			h.requireEnd(domain.CordonAdoptionDraining, "")
			tc.change(h)
			if h.step() {
				t.Error("restarted")
			}
			if last := h.requireEnd(domain.CordonAdoptionDeferred, tc.reason); last.ActivatedRevision != 0 {
				t.Error("the candidate's pin was saved")
			}
			h.requireNewWork(nil)
		})
	}
}

func TestARestartNeverFinishesAnUnsavedAttempt(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t, domain.AgentVendorClaude)
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
	crash, stop := context.WithCancel(t.Context())
	h.proving = func(context.Context) error { stop(); return crash.Err() }
	if _, err := h.worker.step(crash); !errors.Is(err, context.Canceled) {
		t.Fatalf("step = %v, want the shutdown", err)
	}
	h.requireEnd(domain.CordonAdoptionProving, "")
	h.restart()
	h.step()
	last := h.requireEnd(domain.CordonAdoptionDeferred, domain.CordonAdoptionInterrupted)
	h.proving = func(context.Context) error { return nil }
	h.now = *last.RetryAt
	h.step()
	h.requireEnd(domain.CordonAdoptionDraining, "")
	h.restart()
	if h.step() {
		t.Fatal("restarted into an attempt the crash interrupted")
	}
	h.requireEnd(domain.CordonAdoptionDeferred, domain.CordonAdoptionInterrupted)
	h.requireNewWork(nil)
}

func committedHost(t *testing.T) *adoptionHost {
	t.Helper()
	h := newAdoptionHost(t, domain.AgentVendorClaude)
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
	h.uninstall(domain.AgentVendorClaude, "first")
	h.step()
	if !h.step() {
		t.Fatal("the proved build wasn't saved")
	}
	h.requireEnd(domain.CordonAdoptionCommitted, "")
	return h
}

func TestACrashAfterTheSaveRestartsIntoTheSavedBuild(t *testing.T) {
	t.Parallel()
	h := committedHost(t)
	h.start()
	if !h.step() {
		t.Fatal("a daemon still on the earlier pin didn't restart")
	}
	h.requireNewWork(store.ErrCordonAdoptionInForce)
	h.restart()
	h.step()
	h.requireEnd(domain.CordonAdoptionServing, "")
}

func TestAnUnprovedSwitchGoesBackToTheEarlierBuild(t *testing.T) {
	t.Parallel()
	failed := func() (bool, error) {
		return false, adoptionFailure(domain.CordonAdoptionConformanceFailed, "the pass failed")
	}
	for name, tc := range map[string]struct {
		unproved func(*adoptionHost)
		wait     time.Duration
	}{
		"its proof fails":         {func(h *adoptionHost) { h.confirms = failed; h.restart() }, 0},
		"its proof never arrives": {func(h *adoptionHost) { h.confirms = func() (bool, error) { return false, nil }; h.restart() }, cordonAdoptionConfirmFor},
		"its cordon won't compose": {func(h *adoptionHost) {
			h.failure = &StoredCompositionError{Err: cordonCheckError(errors.New("bad CLI"))}
			h.restart()
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := committedHost(t)
			tc.unproved(h)
			if tc.wait > 0 {
				if h.step() {
					t.Fatal("went back before the proof had its time")
				}
				h.now = h.now.Add(tc.wait)
			}
			if !h.step() {
				t.Fatal("didn't restart into the earlier build")
			}
			last := h.requireEnd(domain.CordonAdoptionRestoring, domain.CordonAdoptionServingUnproved)
			if h.saved().Pin(domain.AgentVendorClaude) != last.Prior {
				t.Fatal("the earlier pin wasn't saved")
			}
			h.requireNewWork(store.ErrCordonAdoptionInForce)
			h.failure, h.confirms = nil, func() (bool, error) { return true, nil }
			h.restart()
			h.step()
			h.requireEnd(domain.CordonAdoptionRestored, domain.CordonAdoptionServingUnproved)
			h.requireNewWork(nil)
			h.now = h.now.Add(24 * time.Hour)
			h.step()
			if len(h.proofs) != 1 {
				t.Errorf("proved the restored-over build %d times, want once", len(h.proofs))
			}
		})
	}
}

func TestAnUnprovedSwitchNeverFallsBackWithoutAuthority(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*adoptionHost)
		state  domain.CordonAdoptionState
		reason domain.CordonAdoptionReason
	}{
		"the owner turned updates off": {func(h *adoptionHost) {
			settings := h.saved()
			settings.AdoptVendorUpdates = nil
			h.save(settings, "cli:owner")
		}, domain.CordonAdoptionUnserved, domain.CordonAdoptionFallbackNotAllowed},
		"the earlier copy is gone": {func(h *adoptionHost) {
			kept, err := h.worker.keptPrior(h.attempts()[0])
			if err != nil {
				h.t.Fatal(err)
			}
			if err := os.Remove(kept.Path); err != nil {
				h.t.Fatal(err)
			}
		}, domain.CordonAdoptionUnserved, domain.CordonAdoptionFallbackMissing},
		"the owner saved another pin": {func(h *adoptionHost) {
			h.save(h.saved().WithPin(domain.AgentVendorClaude,
				domain.CordonPin{Path: "/opt/claude", SHA256: strings.Repeat("e", 64)}), "cli:owner")
		}, domain.CordonAdoptionSuperseded, domain.CordonAdoptionSettingsChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := committedHost(t)
			for _, launch := range cordonedLaunchProofs {
				h.recordLaunchProof(launch)
			}
			h.confirms = func() (bool, error) {
				return false, adoptionFailure(domain.CordonAdoptionLaunchProofFailed, "a launch fell short on the new build")
			}
			h.restart()
			tc.change(h)
			saved := h.saved().Pin(domain.AgentVendorClaude)
			if h.step() {
				t.Fatal("restarted")
			}
			h.requireEnd(tc.state, tc.reason)
			if h.saved().Pin(domain.AgentVendorClaude) != saved {
				t.Error("the saved pin moved")
			}
			h.requireNewWork(nil)
			h.requireStandingLaunches(0)
		})
	}
}

func TestAFallbackWaitsForAnotherControlAndEndsUnserved(t *testing.T) {
	t.Parallel()
	h := committedHost(t)
	for _, launch := range cordonedLaunchProofs {
		h.recordLaunchProof(launch)
	}
	asked := 0
	h.confirms = func() (bool, error) {
		asked++
		return false, adoptionFailure(domain.CordonAdoptionLaunchProofFailed, "a launch fell short")
	}
	h.restart()
	if err := RequestExecutionPause(t.Context(), h.store, "cli:operator", h.now); err != nil {
		t.Fatal(err)
	}
	if h.step() {
		t.Fatal("went back under the operator's pause")
	}
	if asked != 0 {
		t.Fatal("ran a proof under the operator's pause")
	}
	h.requireEnd(domain.CordonAdoptionCommitted, "")
	requirePauseState(t, h.store, domain.ExecutionPauseRequested)
	if _, err := ResumeExecution(t.Context(), h.store, "cli:operator", h.now); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(cordonAdoptionConfirmEvery)
	if !h.step() {
		t.Fatal("didn't go back once the pause cleared")
	}
	settled := 0
	h.restart()
	h.worker.settled = func(context.Context) error { settled++; return nil }
	h.step()
	h.requireEnd(domain.CordonAdoptionUnserved, domain.CordonAdoptionFallbackUnproved)
	if settled != 1 {
		t.Errorf("reported the settled switch %d times, want once", settled)
	}
	h.requireNewWork(nil)
	h.requireStandingLaunches(0)
	trouble := testTrouble(h.store)
	cards := func(want int) {
		t.Helper()
		if err := trouble.converge(t.Context()); err != nil {
			t.Fatal(err)
		}
		items := troubleItems(t, h.store)
		if len(items) != want {
			t.Fatalf("%d host cards, want %d", len(items), want)
		}
		for _, item := range items {
			if !strings.Contains(item.Reason, "claude CLI from 2.1.3 to 2.1.4") {
				t.Fatalf("the card says %q, want the failed update", item.Reason)
			}
		}
	}
	setHostCondition(t, h.store, domain.DaemonHostID, domain.ExecutionHostProofNotCurrent, true)
	cards(1)
	setHostCondition(t, h.store, domain.DaemonHostID, domain.ExecutionHostProofNotCurrent, false)
	cards(0)
	for _, launch := range cordonedLaunchProofs {
		if launch.launch() != domain.StageNameReview || launch.vendor == domain.AgentVendorClaude {
			h.recordLaunchProof(launch)
		}
	}
	cards(1)
	h.recordLaunchProof(cordonedCodexReviewProof)
	cards(1)
	for _, item := range troubleItems(t, h.store) {
		if !strings.Contains(item.Reason, "approves `proof_launch`") {
			t.Errorf("the card says %q, want the approval the Antigravity proof needs", item.Reason)
		}
	}
	if err := RecordObservedAdapterConformance(t.Context(), h.store, cordonedAntigravityReviewProof.proof,
		nil, errors.New("fell short"), h.now); err != nil {
		t.Fatal(err)
	}
	cards(1)
	h.recordLaunchProof(cordonedAntigravityReviewProof)
	cards(0)
}

func TestAWithdrawnLaunchProofClosesTheWriterGateWithOneCard(t *testing.T) {
	t.Parallel()
	h := committedHost(t)
	for _, launch := range cordonedLaunchProofs {
		h.recordLaunchProof(launch)
	}
	h.failure = &StoredCompositionError{Err: cordonCheckError(errors.New("bad CLI"))}
	h.restart()
	if !h.step() {
		t.Fatal("didn't go back")
	}
	gate := newAgentSelectionGate(h.store, nil)
	gate.check = func(ctx context.Context) *RoleAdmissionError {
		if stands, err := adapterProofStands(ctx, h.store, cordonedWriterProof); err != nil || stands {
			return nil
		}
		return &RoleAdmissionError{Role: domain.RoleImplementer, Err: &engine.AgentAdmissionRefusal{
			Refusal: domain.AdmissionRefusal{Check: domain.AdmissionCheckAgentLaunchCoverage},
		}}
	}
	if err := gate.admit(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.worker.settled = func(ctx context.Context) error {
		return ActivateAgentSelection(ctx, h.store, gate.holdUncovered(ctx), h.now)
	}
	h.step()
	h.requireEnd(domain.CordonAdoptionUnserved, domain.CordonAdoptionFallbackUnproved)
	if err := gate.admit(t.Context()); err == nil {
		t.Error("the gate admits writers on a build whose launches never proved")
	}
	if err := testTrouble(h.store).converge(t.Context()); err != nil {
		t.Fatal(err)
	}
	var items []domain.AttentionItem
	if err := h.store.Read(t.Context(), func(tx *store.ReadTx) (err error) {
		items, err = tx.ListOpenAttentionItems(t.Context(), domain.AttentionSystemHealth)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !strings.Contains(items[0].Reason, "claude CLI from 2.1.3 to 2.1.4") {
		t.Errorf("cards = %+v, want one naming the failed update", items)
	}
}

func TestTurningUpdatesOffStopsARunningProof(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAdoptionHost(t, domain.AgentVendorClaude)
		h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
		h.proving = func(ctx context.Context) error {
			settings := h.saved()
			settings.AdoptVendorUpdates = nil
			h.save(settings, "cli:owner")
			<-ctx.Done()
			return ctx.Err()
		}
		h.step()
		h.requireEnd(domain.CordonAdoptionCanceled, domain.CordonAdoptionRevoked)
	})
}

func TestACodexBuildTheOwnerHasNotApprovedIsNeverAdopted(t *testing.T) {
	t.Parallel()
	unapproved := func(context.Context, domain.CordonPin) error { return domain.ErrReviewConfigurationUnapproved }
	h := newAdoptionHost(t, bothVendors...)
	h.install(domain.AgentVendorCodex, "second", "signed 2.1.4")
	installed, err := h.worker.find(domain.AgentVendorCodex)
	if err != nil {
		t.Fatal(err)
	}
	first := h.saved().Pin(domain.AgentVendorCodex)
	h.worker.tools.codexApproved = unapproved
	h.step()
	if attempts := h.attempts(); len(attempts) != 0 || len(h.proofs) != 0 {
		t.Fatalf("attempts %+v and %d proofs, want none", attempts, len(h.proofs))
	}
	h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
	h.now = h.now.Add(cordonAdoptionScanInterval)
	h.step()
	if last := h.requireEnd(domain.CordonAdoptionDraining, ""); last.Vendor != domain.AgentVendorClaude {
		t.Fatalf("attempt on %s, want Claude's update unaffected", last.Vendor)
	}

	h = newAdoptionHost(t, domain.AgentVendorCodex)
	h.install(domain.AgentVendorCodex, "second", "signed 2.1.4")
	var asked []domain.CordonPin
	h.worker.tools.codexApproved = func(_ context.Context, pin domain.CordonPin) error {
		asked = append(asked, pin)
		return nil
	}
	h.step()
	h.requireEnd(domain.CordonAdoptionDraining, "")
	if len(asked) != 1 || asked[0].SHA256 != installed.Pin.SHA256 {
		t.Fatalf("asked for %+v, want the installed build", asked)
	}
	h.worker.tools.codexApproved = unapproved
	if h.step() {
		t.Fatal("restarted into a build whose approval was withdrawn")
	}
	h.requireEnd(domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl)
	if got := h.saved().Pin(domain.AgentVendorCodex).SHA256; got != first.SHA256 {
		t.Fatalf("saved pin = %s, want the first build", got)
	}
	h.requireNewWork(nil)
}

func TestACodexFallbackNeedsTheEarlierBuildsApproval(t *testing.T) {
	t.Parallel()
	h := newAdoptionHost(t, domain.AgentVendorCodex)
	h.install(domain.AgentVendorCodex, "second", "signed 2.1.4")
	h.step()
	if !h.step() {
		t.Fatal("the proved build wasn't saved")
	}
	committed := h.requireEnd(domain.CordonAdoptionCommitted, "")
	h.confirms = func() (bool, error) {
		return false, adoptionFailure(domain.CordonAdoptionConformanceFailed, "the pass failed")
	}
	h.restart()
	h.worker.tools.codexApproved = func(_ context.Context, pin domain.CordonPin) error {
		if pin == committed.Prior {
			return domain.ErrReviewConfigurationUnapproved
		}
		return nil
	}
	if h.step() {
		t.Fatal("restarted into a build the owner's approval no longer names")
	}
	h.requireEnd(domain.CordonAdoptionUnserved, domain.CordonAdoptionFallbackNotAllowed)
	if h.saved().Pin(domain.AgentVendorCodex) != committed.Proposed() {
		t.Fatal("the saved pin moved")
	}
}

func TestDrainInterruptsCordonAdoptionProofAndConfirmationWithoutFailure(t *testing.T) {
	t.Parallel()
	t.Run("proof interrupted ends deferred within five seconds", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newAdoptionHost(t, domain.AgentVendorClaude)
			h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")

			started := make(chan struct{})
			canceled := make(chan struct{})
			release := make(chan struct{})
			h.worker.tools.prove = func(ctx context.Context, _ domain.CordonSettings, _ cordon.RetainedCLI) (domain.Digest, error) {
				close(started)
				<-ctx.Done()
				close(canceled)
				select {
				case <-time.After(10 * time.Second):
				case <-release:
				}
				return "", ctx.Err()
			}

			done := make(chan struct{})
			go func() {
				h.step()
				close(done)
			}()
			<-started
			if counts := h.worker.work.Counts(); counts[domain.RestartBlockerProbe] != 1 {
				t.Fatalf("counts during adoption proof = %v, want 1 probe", counts)
			}

			start := time.Now()
			h.worker.work.Interrupt()
			<-canceled
			if elapsed := time.Since(start); elapsed >= 5*time.Second {
				t.Fatalf("readiness took %v after drain interrupt, want < 5s", elapsed)
			}
			if counts := h.worker.work.Counts(); len(counts) != 0 {
				t.Fatalf("counts immediately after interrupt = %v, want empty", counts)
			}
			close(release)
			<-done
			h.requireEnd(domain.CordonAdoptionDeferred, domain.CordonAdoptionOtherControl)
		})
	})

	t.Run("confirmation interrupted skips fallback and repeats cleanly", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newAdoptionHost(t, domain.AgentVendorClaude)
			h.install(domain.AgentVendorClaude, "second", "signed 2.1.4")
			h.step()
			if !h.step() {
				t.Fatal("the proved build wasn't saved")
			}
			committed := h.requireEnd(domain.CordonAdoptionCommitted, "")
			h.restart()
			h.now = h.now.Add(cordonAdoptionConfirmFor + time.Minute)

			started := make(chan struct{})
			canceled := make(chan struct{})
			release := make(chan struct{})
			h.worker.tools.confirm = func(ctx context.Context, _ time.Time) (bool, error) {
				close(started)
				<-ctx.Done()
				close(canceled)
				select {
				case <-time.After(10 * time.Second):
				case <-release:
				}
				return false, ctx.Err()
			}

			done := make(chan bool, 1)
			go func() {
				done <- h.step()
			}()
			<-started
			start := time.Now()
			h.worker.work.Interrupt()
			<-canceled
			if elapsed := time.Since(start); elapsed >= 5*time.Second {
				t.Fatalf("readiness took %v after drain interrupt, want < 5s", elapsed)
			}
			if counts := h.worker.work.Counts(); len(counts) != 0 {
				t.Fatalf("counts immediately after interrupt = %v, want empty", counts)
			}
			close(release)
			if restart := <-done; restart {
				t.Fatal("interrupted confirmation triggered fallback restart")
			}
			if h.saved().Pin(domain.AgentVendorClaude) != committed.Proposed() {
				t.Fatal("interrupted confirmation moved the saved pin")
			}
			h.requireEnd(domain.CordonAdoptionCommitted, "")

			h.worker.work.ClearInterrupt()
			h.now = h.now.Add(cordonAdoptionConfirmEvery + time.Second)
			h.worker.tools.confirm = func(context.Context, time.Time) (bool, error) { return true, nil }
			if h.step() {
				t.Fatal("confirmation requested restart after proving")
			}
			h.requireEnd(domain.CordonAdoptionServing, "")
		})
	})
}
