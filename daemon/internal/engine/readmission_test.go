package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// reconfigurableBackend is a ward-like backend whose configuration, and so
// the digest each image yields, the test changes the way a daemon upgrade
// does. It proves the images in proved.
type reconfigurableBackend struct {
	exec.RunnerBackend
	configuration *string
	proved        *[]string
}

func (b reconfigurableBackend) Name() string {
	return string(domain.BackendFreshVMReadOnlyVolumeHandoff)
}

func (b reconfigurableBackend) ConfigurationDigest() domain.Digest { return b.digestFor("") }

func (b reconfigurableBackend) digestFor(image string) domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(*b.configuration + " configuration of " + image)))
}

func (b reconfigurableBackend) ConformanceFor(image string) (domain.Digest, exec.CapabilitySet, bool) {
	caps := b.Capabilities()
	proved := slices.Contains(*b.proved, image)
	if proved {
		caps[exec.CapNetworklessExport] = struct{}{}
		caps[exec.CapEnforcedProviderEgress] = struct{}{}
	}
	return b.digestFor(image), caps, proved
}

// startAuthorityDriver refuses to start an invocation whose stored admission
// binds another configuration than the backend now yields for its image, as
// the production start authority does before the driver commits an intent
// (admissionauth.Authority.requireRunnableConfiguration). It answers a replay
// of an invocation it knows from its own record first, as the stage driver
// answers one whose intent it can recover, unless cantRecover.
type startAuthorityDriver struct {
	exec.StageDriver
	store       *store.Store
	backend     reconfigurableBackend
	cantRecover *bool
}

func (d startAuthorityDriver) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if !*d.cantRecover {
		if _, err := d.Inspect(ctx, id); !errors.Is(err, exec.ErrUnknownInvocation) {
			return d.StageDriver.Start(ctx, id, spec)
		}
	}
	var admission domain.ExecutionAdmission
	if err := d.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
		return err
	}); err != nil {
		return err
	}
	if admission.ID != spec.AdmissionID {
		return fmt.Errorf("start of %s cites admission %s, the store holds %s", id, spec.AdmissionID, admission.ID)
	}
	if running := d.backend.digestFor(string(admission.ImageRef)); running != admission.BackendConfigurationDigest {
		return fmt.Errorf("admission %s binds %s, the backend yields %s: %w",
			admission.ID, admission.BackendConfigurationDigest, running, domain.ErrAdmissionConfigurationMismatch)
	}
	return d.StageDriver.Start(ctx, id, spec)
}

// startedThenFailed starts its first invocation and then reports a failure,
// as a daemon that crashed after the driver committed its intent and before
// the dispatch was recorded would.
type startedThenFailed struct {
	exec.StageDriver
	failed bool
}

func (d *startedThenFailed) Start(ctx context.Context, id domain.InvocationID, spec exec.StartSpec) error {
	if err := d.StageDriver.Start(ctx, id, spec); err != nil || d.failed {
		return err
	}
	d.failed = true
	return errors.New("injected failure after the driver started")
}

// readmissionFixture is an unattended specification run whose attempt is
// recorded under configuration "A" and left unstarted or started as the
// driver wrapper decides.
type readmissionFixture struct {
	*selectionHoldFixture
	backend       reconfigurableBackend
	configuration string
	proved        []string
	cantRecover   bool
}

func newReadmissionFixture(t *testing.T, wrap func(exec.StageDriver) exec.StageDriver) *readmissionFixture {
	t.Helper()
	h := &readmissionFixture{selectionHoldFixture: newSelectionHoldFixture(t), configuration: "A"}
	h.backend = reconfigurableBackend{
		RunnerBackend: h.engine.admission.backend, configuration: &h.configuration, proved: &h.proved,
	}
	h.engine.admission.backend = h.backend
	h.engine.admission.environment.OperatingMode = domain.ModeUnattended
	h.engine.admission.environment.ReviewConfigurationDigest = "sha256:review-config"
	h.engine.driver = startAuthorityDriver{
		StageDriver: wrap(h.engine.driver), store: h.fixture.store, backend: h.backend,
		cantRecover: &h.cantRecover,
	}
	h.selected = selectionTestImage
	seedUnattendedAdmissionTrust(t, h.fixture.store, h.engine.admission.environment.Base)
	h.prove(t)
	if _, err := h.engine.dispatchPendingInvocations(t.Context()); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	if got := h.storedAdmission(t).BackendConfigurationDigest; got != h.digest() {
		t.Fatalf("recorded admission binds %s, want configuration A's %s", got, h.digest())
	}
	return h
}

// digest is the configuration digest the backend now yields for the
// attempt's image.
func (h *readmissionFixture) digest() domain.Digest {
	return h.backend.digestFor(string(selectionTestImage))
}

// prove publishes ward's proof of the image under the current
// configuration and records its passed conformance.
func (h *readmissionFixture) prove(t *testing.T) {
	t.Helper()
	h.proved = []string{string(selectionTestImage)}
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	record, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendFreshVMReadOnlyVolumeHandoff, Outcome: domain.ConformancePassed,
		ConfigurationDigest: h.digest(), Capabilities: ceiling, ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.fixture.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(t.Context(), domain.DaemonHostID, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *readmissionFixture) storedAdmission(t *testing.T) domain.ExecutionAdmission {
	t.Helper()
	var admission domain.ExecutionAdmission
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), h.invocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admission
}

func (h *readmissionFixture) superseded(t *testing.T) []domain.ExecutionAdmission {
	t.Helper()
	var admissions []domain.ExecutionAdmission
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admissions, err = tx.ListSupersededExecutionAdmissions(t.Context(), h.invocationID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admissions
}

func (h *readmissionFixture) requireHold(t *testing.T, want domain.RunHoldReason) {
	t.Helper()
	hold, found := h.hold(t)
	if !found || hold.Reason != want {
		t.Fatalf("hold = %+v, found %t; want %s", hold, found, want)
	}
}

func (h *readmissionFixture) notice(t *testing.T, occurrence int) (domain.AttentionItem, bool) {
	t.Helper()
	item, found, err := readProductionQuarantineItem(t.Context(), h.fixture.store,
		productionQuarantineOccurrenceID(admissionConfigurationChangedPrefix, "specification-run", occurrence))
	if err != nil {
		t.Fatal(err)
	}
	return item, found
}

// A recorded attempt the driver never started is admitted again under the
// configuration the upgraded daemon yields, and starts. A fresh admission
// the gates refuse holds as a new one would and keeps the stored admission,
// and a later pass retries (#3433).
func TestReadmissionStartsAnAttemptTheDriverNeverStarted(t *testing.T) {
	t.Parallel()
	h := newReadmissionFixture(t, func(driver exec.StageDriver) exec.StageDriver {
		return &failFirstStart{StageDriver: driver}
	})
	stale := h.storedAdmission(t)

	// The daemon stopped while the credentialed attempt held its dispatch
	// reservation.
	if stale.AuthIdentityID == nil {
		t.Fatal("the fixture's admission holds no credential, so it takes no reservation")
	}
	if err := h.fixture.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatching(t.Context(), string(h.invocationID))
	}); err != nil {
		t.Fatal(err)
	}

	// The upgrade changes the digest, and ward holds no proof of the image
	// under it yet: the fresh admission is refused, nothing changes, and the
	// held attempt keeps no pool slot.
	h.configuration = "B"
	h.proved = nil
	if started := h.dispatch(t); started != 0 {
		t.Fatalf("started %d under an unproved configuration", started)
	}
	h.requireHold(t, domain.HoldBackendNotConformant)
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(t.Context(), string(h.invocationID))
		if err == nil && entry.Status != "pending" {
			t.Errorf("held attempt's intent is %q, want its reservation released to pending", entry.Status)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.storedAdmission(t); got.ID != stale.ID {
		t.Fatalf("a refused re-admission replaced the stored admission with %s", got.ID)
	}
	if got := h.superseded(t); len(got) != 0 {
		t.Fatalf("a refused re-admission superseded %d admissions", len(got))
	}

	h.prove(t)
	if started := h.dispatch(t); started != 1 {
		t.Fatalf("started %d after the proof, want the re-admitted attempt", started)
	}
	fresh := h.storedAdmission(t)
	if fresh.BackendConfigurationDigest != h.digest() {
		t.Fatalf("re-admission binds %s, want configuration B's %s", fresh.BackendConfigurationDigest, h.digest())
	}
	if got := h.superseded(t); len(got) != 1 || got[0].ID != stale.ID {
		t.Fatalf("superseded admissions = %+v, want the configuration A admission", got)
	}
	if _, err := h.engine.driver.Inspect(t.Context(), h.invocationID); err != nil {
		t.Fatalf("the driver does not know the re-admitted attempt: %v", err)
	}
	if _, found := h.hold(t); found {
		t.Fatal("the hold outlived the start")
	}
}

// configuredOnInspect yields configuration A from its first Inspect on, as a
// host that names its configuration during a pass does.
type configuredOnInspect struct {
	exec.StageDriver
	configuration *string
}

func (d configuredOnInspect) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	*d.configuration = "A"
	return d.StageDriver.Inspect(ctx, id)
}

// A recorded attempt whose configuration is yielded again between a pass's
// first read of it and the fresh admission starts under its stored
// admission, rather than stopping the pass.
func TestReadmissionKeepsAnAdmissionThatIsCurrentAgain(t *testing.T) {
	t.Parallel()
	h := newReadmissionFixture(t, func(driver exec.StageDriver) exec.StageDriver {
		return &failFirstStart{StageDriver: driver}
	})
	stale := h.storedAdmission(t)
	h.engine.driver = configuredOnInspect{h.engine.driver, &h.configuration}
	h.configuration = "unnamed"
	if started := h.dispatch(t); started != 1 {
		t.Fatalf("started %d, want the stored admission's attempt", started)
	}
	if got := h.storedAdmission(t); got.ID != stale.ID || len(h.superseded(t)) != 0 {
		t.Fatalf("stored admission = %s with %d superseded, want %s alone", got.ID, len(h.superseded(t)), stale.ID)
	}
}

// requireNotReadmitted checks the attempt keeps the admission it started
// under, with none superseded, and the state its dispatch intent is in.
func (h *readmissionFixture) requireNotReadmitted(t *testing.T, stale domain.ExecutionAdmission, intent string) {
	t.Helper()
	if got := h.storedAdmission(t); got.ID != stale.ID {
		t.Fatalf("a started attempt was re-admitted as %s", got.ID)
	}
	if got := h.superseded(t); len(got) != 0 {
		t.Fatalf("a started attempt superseded %d admissions", len(got))
	}
	if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(t.Context(), string(h.invocationID))
		if err == nil && entry.Status != intent {
			t.Errorf("the attempt's intent is %q, want %q", entry.Status, intent)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A recorded attempt the driver already started may have run its writer, so
// it is never admitted again. The driver answers its replay, and one it still
// holds settles on that pass with nothing started and no notice, whether its
// run is under way or has ended (#3893).
func TestReadmissionSettlesAStartedAttemptTheDriverHolds(t *testing.T) {
	t.Parallel()
	for status, live := range map[exec.Status]bool{exec.StatusRunning: true, exec.StatusCompleted: false} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			h := newReadmissionFixture(t, func(driver exec.StageDriver) exec.StageDriver {
				return inspectedAs{&startedThenFailed{StageDriver: driver}, exec.Inspection{Status: status, Live: live}}
			})
			stale := h.storedAdmission(t)
			h.configuration = "B"
			h.prove(t)
			for pass := 1; pass <= 2; pass++ {
				if started := h.dispatch(t); started != 0 {
					t.Fatalf("pass %d started %d", pass, started)
				}
				h.requireNotReadmitted(t, stale, "dispatched")
				if _, found := h.notice(t, 1); found {
					t.Fatalf("pass %d raised a notice", pass)
				}
				if _, found := h.hold(t); found {
					t.Fatalf("pass %d left a hold", pass)
				}
			}
			var started int
			if err := h.fixture.store.Read(t.Context(), func(tx *store.ReadTx) error {
				milestones, err := tx.ListRunMilestones(t.Context(), "specification-run")
				for _, milestone := range milestones {
					if milestone.Kind == domain.MilestoneInvocationStarted && *milestone.InvocationID == h.invocationID {
						started++
					}
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if started != 1 {
				t.Fatalf("%d started milestones, want one", started)
			}
		})
	}
}

// inspectedAs answers inspection for every invocation its driver knows.
type inspectedAs struct {
	exec.StageDriver
	inspection exec.Inspection
}

func (d inspectedAs) Inspect(ctx context.Context, id domain.InvocationID) (exec.Inspection, error) {
	if _, err := d.StageDriver.Inspect(ctx, id); err != nil {
		return exec.Inspection{}, err
	}
	return d.inspection, nil
}

// A started attempt the driver can't recover under the moved configuration
// keeps its backend_not_conformant hold and its dispatch reservation, and
// raises one notice, which later passes converge on and the start releases.
// The check made outside the pass and the start itself refuse it alike, and
// Inspect's own refusal doesn't keep the replay from being made.
func TestReadmissionLeavesAStartedAttemptHeldWithANotice(t *testing.T) {
	t.Parallel()
	for _, refuser := range []string{"start", "check", "inspect"} {
		t.Run(refuser, func(t *testing.T) {
			t.Parallel()
			testStartedAttemptHeldWithANotice(t, refuser)
		})
	}
}

func testStartedAttemptHeldWithANotice(t *testing.T, refuser string) {
	h := newReadmissionFixture(t, func(driver exec.StageDriver) exec.StageDriver {
		return &startedThenFailed{StageDriver: driver}
	})
	lock, err := daemonlock.Acquire(h.fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	h.engine.databaseLock = lock
	dispatch := func() int {
		t.Helper()
		started := h.dispatch(t)
		if h.engine.startAuthority != nil {
			h.engine.startChecks.runs.Wait()
			started += h.dispatch(t)
		}
		return started
	}
	stale := h.storedAdmission(t)
	h.configuration = "B"
	h.prove(t)
	h.cantRecover = true
	driver := h.engine.driver
	switch refuser {
	case "check":
		h.engine.startAuthority = driver.Start
		h.engine.driver = refusingDriver{driver, errors.New("a refused check reached the driver")}
	case "inspect":
		h.engine.driver = inspectDriver{driver, fmt.Errorf("authenticate current intent: %w", domain.ErrAdmissionConfigurationMismatch)}
	}
	for pass := 1; pass <= 2; pass++ {
		if started := dispatch(); started != 0 {
			t.Fatalf("pass %d started %d", pass, started)
		}
		h.requireHold(t, domain.HoldBackendNotConformant)
		item, found := h.notice(t, 1)
		if !found || item.Status != domain.StatusOpen || item.Type != domain.AttentionExecutionFailure ||
			item.Reason != admissionConfigurationChangedReason(h.invocationID) {
			t.Fatalf("pass %d notice = %+v, found %t; want the open execution_failure notice", pass, item, found)
		}
		if _, found := h.notice(t, 2); found {
			t.Fatalf("pass %d raised a second notice", pass)
		}
		h.requireNotReadmitted(t, stale, "dispatching")
	}
	h.engine.driver, h.engine.startAuthority = driver, nil

	// Back on the configuration it started under, the attempt starts and
	// the notice is released.
	h.configuration = "A"
	if started := dispatch(); started != 0 {
		t.Fatalf("started %d; the driver had already started the attempt", started)
	}
	if item, _ := h.notice(t, 1); item.Status == domain.StatusOpen {
		t.Fatal("the notice outlived the start")
	}
	h.requireNotReadmitted(t, stale, "dispatched")
	if _, found := h.hold(t); found {
		t.Fatal("the hold outlived the start")
	}
}

// proveHost records that host passed class's proof under digest, declaring
// capabilities.
func proveHost(
	t *testing.T, st *store.Store, host domain.ExecutionHostID, class domain.RunnerBackendClass,
	digest domain.Digest, capabilities domain.CapabilitySnapshot,
) {
	t.Helper()
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: class, Outcome: domain.ConformancePassed, ConfigurationDigest: digest,
		Capabilities: capabilities, ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(t.Context(), host, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// namedHostAttempt is an unattended writer attempt under the cordon recorded
// on the named host studio, whose first start the driver wrapper failed, and
// whose dispatch reservation still stands. The daemon's host can't take it.
type namedHostAttempt struct {
	cordonedImplementer
	class   domain.RunnerBackendClass
	digests map[domain.ExecutionHostID]domain.Digest
	stale   domain.ExecutionAdmission
}

func newNamedHostAttempt(
	t *testing.T, class domain.RunnerBackendClass, wrap func(exec.StageDriver) exec.StageDriver,
) *namedHostAttempt {
	t.Helper()
	h := &namedHostAttempt{
		cordonedImplementer: newCordonedImplementer(t), class: class,
		digests: make(map[domain.ExecutionHostID]domain.Digest),
	}
	h.engine.admission.cordons = nil
	h.engine.admission.hostConfiguration = func(
		host domain.ExecutionHostID, got domain.RunnerBackendClass,
	) domain.Digest {
		if got != class {
			return ""
		}
		return h.digests[host]
	}
	if class.Uncordoned() {
		setUncordoned(h.engine, class.NeedsSimulator(), class.NeedsDesktopControl())
	}
	h.addHost(t, "studio")
	lock, err := daemonlock.Acquire(h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	h.engine.databaseLock = lock
	h.engine.driver = wrap(h.engine.driver)
	if _, err := h.engine.Reconcile(t.Context()); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	h.stale = h.admission(t)
	if h.stale.Host() != "studio" || h.stale.Backend != string(class) || h.stale.AuthIdentityID == nil {
		t.Fatalf("recorded %s on %s with credential %v, want %s on studio with one",
			h.stale.Backend, h.stale.Host(), h.stale.AuthIdentityID, class)
	}
	if err := h.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.MarkOutboxDispatching(t.Context(), string(h.id))
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

// addHost adds a named host in conditions whose gate is composed and whose
// proof of the attempt's class passed.
func (h *namedHostAttempt) addHost(
	t *testing.T, host domain.ExecutionHostID, conditions ...domain.ExecutionHostCondition,
) {
	t.Helper()
	addRunnerHost(t, h.store, host, conditions...)
	capabilities, _ := domain.ProvableCapabilities(h.class)
	h.digests[host] = domain.Digest(contentaddr.Sum([]byte(host)))
	proveHost(t, h.store, host, h.class, h.digests[host], capabilities)
	h.engine.admission.namedHosts = append(h.engine.admission.namedHosts, host)
}

func (h *namedHostAttempt) set(t *testing.T, host domain.ExecutionHostID, condition domain.ExecutionHostCondition) {
	t.Helper()
	if err := h.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), host, condition, *h.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *namedHostAttempt) clear(t *testing.T, host domain.ExecutionHostID, condition domain.ExecutionHostCondition) {
	t.Helper()
	if err := h.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(t.Context(), host, condition)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (h *namedHostAttempt) admission(t *testing.T) domain.ExecutionAdmission {
	t.Helper()
	var admission domain.ExecutionAdmission
	if err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
		var err error
		admission, err = tx.GetExecutionAdmissionRecord(t.Context(), h.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return admission
}

// requireStays checks the attempt keeps its stored admission, with none
// superseded and no notice raised, and the state its dispatch intent is in.
func (h *namedHostAttempt) requireStays(t *testing.T, intent string) {
	t.Helper()
	if got := h.admission(t); got.ID != h.stale.ID {
		t.Errorf("stored admission is %s on %s, want the recorded one", got.ID, got.Host())
	}
	if err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
		superseded, err := tx.ListSupersededExecutionAdmissions(t.Context(), h.id)
		if err != nil {
			return err
		}
		entry, err := tx.GetOutbox(t.Context(), string(h.id))
		if len(superseded) != 0 || entry.Status != intent {
			t.Errorf("%d superseded and intent %q, want none superseded and %q", len(superseded), entry.Status, intent)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.requireNoNotice(t)
}

func (h *namedHostAttempt) requireNoNotice(t *testing.T) {
	t.Helper()
	if _, found, err := readProductionQuarantineItem(t.Context(), h.store,
		productionQuarantineOccurrenceID(admissionConfigurationChangedPrefix, h.runID, 1)); err != nil || found {
		t.Errorf("configuration notice found %t, %v", found, err)
	}
}

func failFirst(driver exec.StageDriver) exec.StageDriver { return &failFirstStart{StageDriver: driver} }

// An attempt the driver never started whose host turns unreachable, or whose
// host's launcher is another build, is placed again on an open host and starts
// there, though its own host sorts first and its configuration stands (#3784).
func TestReadmissionMovesAnAttemptOffAHostThatIsAway(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		for _, condition := range []domain.ExecutionHostCondition{
			domain.ExecutionHostUnreachable, domain.ExecutionHostOtherBuild,
		} {
			t.Run(string(class)+" "+string(condition), func(t *testing.T) {
				t.Parallel()
				h := newNamedHostAttempt(t, class, failFirst)
				h.addHost(t, "yew")
				h.set(t, "studio", condition)
				if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
					t.Fatalf("dispatch = %d, %v; want the attempt started on yew", started, err)
				}
				fresh := h.admission(t)
				spec, _ := h.driver.StartSpec(h.id)
				if fresh.ID == h.stale.ID || fresh.Host() != "yew" || fresh.BackendConfigurationDigest != h.digests["yew"] ||
					spec.AdmissionID != fresh.ID || spec.ExecutionHostID != "yew" {
					t.Fatalf("admission %s on %s, started under %s on %s; want a fresh one on yew",
						fresh.ID, fresh.Host(), spec.AdmissionID, spec.ExecutionHostID)
				}
				h.requireNoNotice(t)
			})
		}
	}
}

// With no other host open to it, an attempt whose host is away gives back its
// dispatch reservation, waits under cordoned_launch_cap, and starts on its own
// host under its stored admission when that one is the first back.
func TestReadmissionWaitsWhenNoOtherHostIsOpen(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedDesktopHostProcess,
	} {
		for name, others := range map[string]map[domain.ExecutionHostID]domain.ExecutionHostCondition{
			"the only host":         {},
			"the lowest id":         {"yew": domain.ExecutionHostUnreachable},
			"one of several closed": {"attic": domain.ExecutionHostMemoryPressure, "yew": domain.ExecutionHostLost},
		} {
			t.Run(string(class)+" "+name, func(t *testing.T) {
				t.Parallel()
				h := newNamedHostAttempt(t, class, failFirst)
				for host, condition := range others {
					h.addHost(t, host, condition)
				}
				h.set(t, "studio", domain.ExecutionHostUnreachable)
				for pass := 1; pass <= 2; pass++ {
					if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 0 {
						t.Fatalf("pass %d dispatch = %d, %v; want the attempt held", pass, started, err)
					}
					h.requireStays(t, "pending")
					hold := storedRunHold(t, h.store, h.runID)
					if hold == nil || hold.Reason != domain.HoldCordonedLaunchCap || hold.CordonedLaunch == nil ||
						!slices.ContainsFunc(hold.CordonedLaunch.Hosts, func(host domain.CordonedLaunchHost) bool {
							return host.HostID == "studio" && slices.Contains(host.Conditions, domain.ExecutionHostUnreachable)
						}) {
						t.Fatalf("pass %d hold = %+v, want cordoned_launch_cap with studio unreachable", pass, hold)
					}
				}
				h.clear(t, "studio", domain.ExecutionHostUnreachable)
				if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
					t.Fatalf("dispatch = %d, %v; want the attempt started on its own host", started, err)
				}
				if spec, _ := h.driver.StartSpec(h.id); spec.AdmissionID != h.stale.ID || spec.ExecutionHostID != "studio" {
					t.Fatalf("started under %s on %s, want the stored admission on studio", spec.AdmissionID, spec.ExecutionHostID)
				}
				if hold := storedRunHold(t, h.store, h.runID); hold != nil {
					t.Fatalf("hold after the start = %+v", hold)
				}
			})
		}
	}
}

// A host that is lost, full, pressured, or unproven keeps its launches, though
// another host is open: the attempt starts under its stored admission.
func TestReadmissionKeepsAnAttemptOnAHostThatServes(t *testing.T) {
	t.Parallel()
	const full, lostAndAway = "full", "lost and unreachable"
	for _, condition := range []domain.ExecutionHostCondition{
		full, domain.ExecutionHostLost, lostAndAway, domain.ExecutionHostMemoryPressure, domain.ExecutionHostProofNotCurrent,
	} {
		t.Run(string(condition), func(t *testing.T) {
			t.Parallel()
			h := newNamedHostAttempt(t, domain.BackendCordonedHostProcess, failFirst)
			h.addHost(t, "yew")
			switch condition {
			case full:
				// The attempt itself takes the host's one place.
				if err := h.store.Write(t.Context(), func(tx *store.WriteTx) error {
					one := 1
					_, err := tx.SetExecutionHostCordonedCountOverride(t.Context(), "studio", &one)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			case lostAndAway:
				h.set(t, "studio", domain.ExecutionHostLost)
				h.set(t, "studio", domain.ExecutionHostUnreachable)
			default:
				h.set(t, "studio", condition)
			}
			if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
				t.Fatalf("dispatch = %d, %v; want the attempt started", started, err)
			}
			if spec, _ := h.driver.StartSpec(h.id); spec.AdmissionID != h.stale.ID {
				t.Fatalf("started under %s, want the stored admission", spec.AdmissionID)
			}
			h.requireStays(t, "dispatched")
		})
	}
}

// An attempt the driver knows, or that it can't answer for, is never placed
// again, because its writer may be running on the host that is away. Neither
// raises the configuration notice, and one the driver can't answer for keeps
// its dispatch reservation.
func TestReadmissionNeverMovesAnAttemptThatMayBeRunning(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class)+" started", func(t *testing.T) {
			t.Parallel()
			h := newNamedHostAttempt(t, class, func(driver exec.StageDriver) exec.StageDriver {
				return &startedThenFailed{StageDriver: driver}
			})
			h.addHost(t, "yew")
			h.set(t, "studio", domain.ExecutionHostUnreachable)
			if _, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil {
				t.Fatalf("dispatch = %v, want the replay to reach the driver that runs it", err)
			}
			h.requireStays(t, "dispatched")
		})
		t.Run(string(class)+" unreadable", func(t *testing.T) {
			t.Parallel()
			h := newNamedHostAttempt(t, class, failFirst)
			h.addHost(t, "yew")
			h.set(t, "studio", domain.ExecutionHostUnreachable)
			unreadable := errors.New("the driver can't answer")
			h.engine.driver = inspectDriver{h.engine.driver, unreadable}
			if started, err := h.engine.dispatchPendingInvocations(t.Context()); started != 0 || !errors.Is(err, unreadable) {
				t.Fatalf("dispatch = %d, %v; want the Inspect error", started, err)
			}
			h.requireStays(t, "dispatching")

			// Nor is its reservation released where its configuration moved.
			for _, digest := range []domain.Digest{"", agentTestDigest("7")} {
				h.digests["studio"] = digest
				if _, err := h.engine.dispatchPendingInvocations(t.Context()); !errors.Is(err, unreadable) {
					t.Fatalf("dispatch with studio on %q = %v; want the Inspect error", digest, err)
				}
				h.requireStays(t, "dispatching")
			}
		})
	}
}

// A started cordoned attempt whose named host has named no configuration
// since this daemon started holds only itself, under its host and with no
// notice (#3784). Once the host names another configuration the driver answers
// the replay, and the attempt it holds settles (#3893).
func TestStartedCordonedAttemptWaitsForItsHostToNameAConfiguration(t *testing.T) {
	t.Parallel()
	h := newNamedHostAttempt(t, domain.BackendCordonedHostProcess, func(driver exec.StageDriver) exec.StageDriver {
		return &startedThenFailed{StageDriver: driver}
	})
	h.digests["studio"] = ""
	driver := h.engine.driver
	for pass, inspect := range []exec.StageDriver{
		driver,
		// What the stage driver answers once its own re-check of the started
		// attempt finds no configuration to match.
		inspectDriver{driver, fmt.Errorf("authenticate current intent: %w", domain.ErrAdmissionConfigurationMismatch)},
	} {
		h.engine.driver = inspect
		if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 0 {
			t.Fatalf("pass %d dispatch = %d, %v; want the attempt held and the pass continued", pass, started, err)
		}
		if hold := storedRunHold(t, h.store, h.runID); hold == nil || hold.Reason != domain.HoldCordonedLaunchCap {
			t.Fatalf("pass %d hold = %+v, want cordoned_launch_cap", pass, hold)
		}
		h.requireStays(t, "dispatching")
	}
	h.engine.driver = driver

	h.digests["studio"] = agentTestDigest("7")
	if _, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil {
		t.Fatalf("dispatch = %v, want the attempt settled", err)
	}
	h.requireStays(t, "dispatched")
}

// A replay of a started attempt that the driver refuses for another cause than
// the moved configuration raises no configuration notice and keeps its dispatch
// reservation, because the writer may be running. One with no hold for it
// surfaces, as any start's does.
func TestRefusedReplayOfAStartedAttempt(t *testing.T) {
	t.Parallel()
	// What the stage driver answers while the running configuration has no
	// passed proof, and while the authority can't be reached.
	unproved := fmt.Errorf("authenticate current intent: %w", store.ErrBackendNotConformant)
	unreadable := errors.New("the intent can't be authenticated")
	unreachable := fmt.Errorf("authenticate current intent: %w", stage.ErrRecoveryRetryable)
	for _, test := range []struct {
		name   string
		driver func(exec.StageDriver) exec.StageDriver
		hold   domain.RunHoldReason
		err    error
	}{
		{"unproved start", func(driver exec.StageDriver) exec.StageDriver {
			return refusingDriver{driver, unproved}
		}, domain.HoldBackendNotConformant, nil},
		{"unproved inspect", func(driver exec.StageDriver) exec.StageDriver {
			return inspectDriver{driver, unproved}
		}, domain.HoldBackendNotConformant, nil},
		{"authority unreachable", func(driver exec.StageDriver) exec.StageDriver {
			return refusingDriver{driver, unreachable}
		}, "", nil},
		{"unclassified", func(driver exec.StageDriver) exec.StageDriver {
			return refusingDriver{driver, unreadable}
		}, "", unreadable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newNamedHostAttempt(t, domain.BackendCordonedHostProcess, func(driver exec.StageDriver) exec.StageDriver {
				return &startedThenFailed{StageDriver: driver}
			})
			h.digests["studio"] = agentTestDigest("7")
			h.engine.driver = test.driver(h.engine.driver)
			for pass := 1; pass <= 2; pass++ {
				if started, err := h.engine.dispatchPendingInvocations(t.Context()); started != 0 || !errors.Is(err, test.err) {
					t.Fatalf("pass %d dispatch = %d, %v; want 0, %v", pass, started, err, test.err)
				}
				var reason domain.RunHoldReason
				if hold := storedRunHold(t, h.store, h.runID); hold != nil {
					reason = hold.Reason
				}
				if reason != test.hold {
					t.Fatalf("pass %d hold = %q, want %q", pass, reason, test.hold)
				}
				h.requireStays(t, "dispatching")
			}
		})
	}
}

// An attempt on a lost host that has named no configuration, as after a
// daemon restart, isn't placed again through the changed digest either: it
// goes to the driver under its stored admission, which ends it (#2167).
// Re-admission, which a host declared lost since dispatch read it still
// reaches, holds it for that host and gives back its place.
func TestReadmissionKeepsASilentLostHostsAttempt(t *testing.T) {
	t.Parallel()
	silentAndLost := func(t *testing.T) *namedHostAttempt {
		t.Helper()
		h := newNamedHostAttempt(t, domain.BackendCordonedHostProcess, failFirst)
		h.addHost(t, "yew")
		h.set(t, "studio", domain.ExecutionHostLost)
		h.digests["studio"] = ""
		return h
	}
	t.Run("dispatch", func(t *testing.T) {
		t.Parallel()
		h := silentAndLost(t)
		if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != 1 {
			t.Fatalf("dispatch = %d, %v; want the attempt handed to the driver", started, err)
		}
		if spec, _ := h.driver.StartSpec(h.id); spec.AdmissionID != h.stale.ID {
			t.Fatalf("started under %s, want the stored admission", spec.AdmissionID)
		}
		h.requireStays(t, "dispatched")
	})
	t.Run("readmission", func(t *testing.T) {
		t.Parallel()
		h := silentAndLost(t)
		// A host is declared lost while it can't be reached, and lost decides.
		h.set(t, "studio", domain.ExecutionHostUnreachable)
		var entry store.QueueEntry
		if err := h.store.Read(t.Context(), func(tx *store.ReadTx) error {
			var err error
			entry, err = tx.GetOutbox(t.Context(), string(h.id))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		binding, err := h.engine.pendingIntentBinding(t.Context(), entry)
		if err != nil {
			t.Fatal(err)
		}
		reserved, held, err := h.engine.readmitStaleAdmission(t.Context(), binding, domain.Stage{}, h.id)
		var capped *domain.CordonedLaunchCapError
		if !reserved || held || !errors.Is(err, errHostsClosed) || !errors.As(err, &capped) ||
			!slices.EqualFunc(capped.Hold.Hosts, []domain.CordonedLaunchHost{
				closedHost("studio", domain.ExecutionHostLost),
			}, func(a, b domain.CordonedLaunchHost) bool {
				return a.HostID == b.HostID && slices.Equal(a.Conditions, b.Conditions)
			}) {
			t.Fatalf("readmission = %t, %v; want a held reservation refused with studio lost", reserved, err)
		}
		refused := h.engine.refuseStart(t.Context(), entry, h.id, reserved, err)
		if reason, ok := dispatchHoldReason(refused); !ok || reason != domain.HoldCordonedLaunchCap {
			t.Fatalf("refused start = %v (hold %s), want cordoned_launch_cap", refused, reason)
		}
		h.requireStays(t, "pending")
	})
}

// A host removed between the read that offered it and the write that places
// the attempt holds that attempt alone. Any other missing record, and an offer
// the store refuses for a host that is still recorded, ends the pass.
func TestRemovedHostHoldsOnlyTheAttemptItWasOfferedTo(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	addRunnerHost(t, f.store, "studio")
	for class, refusal := range map[domain.RunnerBackendClass]error{
		domain.BackendCordonedHostProcess:            store.ErrNotFound,
		domain.BackendUncordonedSimulatorHostProcess: domain.ErrUncordonedOnDaemonOwnerHost,
	} {
		offer := func(host domain.ExecutionHostID) domain.ExecutionAdmission {
			return domain.ExecutionAdmission{Backend: string(class), ExecutionHostID: host}
		}
		refused := fmt.Errorf("place the launch: %w", refusal)
		err := f.engine.holdOffers(t.Context(), refused, offer("studio"), offer("removed"))
		if reason, ok := dispatchHoldReason(err); !errors.Is(err, refusal) || !invocationDispatchHold(err) ||
			!ok || reason != domain.HoldBackendNotConformant {
			t.Errorf("%s offered a removed host = %v (hold %s), want it to hold the attempt", class, err, reason)
		}
		err = f.engine.holdOffers(t.Context(), refused, offer("studio"), offer(domain.DaemonHostID))
		if !errors.Is(err, refusal) || invocationDispatchHold(err) {
			t.Errorf("%s with every host recorded = %v, want it to end the pass", class, err)
		}
	}
}

// A start check refused for the host an attempt has left doesn't answer for
// the admission that replaced it: the attempt starts on the daemon's host, and
// the refusal never ends that pass.
func TestMovedAttemptIsCheckedUnderItsNewAdmission(t *testing.T) {
	t.Parallel()
	h := newNamedHostAttempt(t, domain.BackendCordonedHostProcess, failFirst)
	h.engine.startAuthority = func(_ context.Context, _ domain.InvocationID, spec exec.StartSpec) error {
		if spec.ExecutionHostID == "studio" {
			return domain.ErrAdmissionConfigurationMismatch
		}
		return nil
	}
	pass := func(want int) {
		t.Helper()
		if started, err := h.engine.dispatchPendingInvocations(t.Context()); err != nil || started != want {
			t.Fatalf("dispatch = %d, %v; want %d started", started, err, want)
		}
		h.engine.startChecks.runs.Wait()
	}
	pass(0)
	h.engine.admission.cordons = daemonCordon(h.cordon)
	h.set(t, "studio", domain.ExecutionHostUnreachable)
	pass(0)
	pass(1)
	if spec, _ := h.driver.StartSpec(h.id); spec.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("started on %s, want the daemon's host", spec.ExecutionHostID)
	}
}
