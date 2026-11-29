package engine

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

// composeCordon gives the fixture's admitter a cordon declaring caps on the
// daemon's host, as WithCordonedWriters does.
func (f inputFilesFixture) composeCordon(caps ...exec.Capability) {
	cordon := execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess), Caps: exec.NewCapabilitySet(caps...),
	}
	f.engine.admission.cordons = daemonCordon(cordon)
}

// daemonCordon is the admitter's cordons with cordon alone, on the daemon's
// host.
func daemonCordon(cordon exec.ConfigurationBoundBackend) map[domain.ExecutionHostID]hostCordon {
	return map[domain.ExecutionHostID]hostCordon{
		domain.DaemonHostID: {backend: cordon, configurationDigest: cordon.ConfigurationDigest()},
	}
}

// setProjectWriterClass stands in for the project's writer_class setting.
func (f inputFilesFixture) setProjectWriterClass(class *domain.RunnerBackendClass) {
	setWriterClass(f.engine, class)
}

func (f inputFilesFixture) requireTaskWarded(t *testing.T) {
	t.Helper()
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.SetTaskWriterClass(t.Context(), domain.TaskWriterClass{
			TaskID: f.taskID, Class: domain.BackendFreshVMReadOnlyVolumeHandoff,
			SetBy: "cli:operator", SetAt: agentTestAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

// recordFirstWriter stores admission as the run's first writer admission
// and binds the fixture's run to the stage the store now holds, as the
// engine's next pass reads it.
func (f inputFilesFixture) recordFirstWriter(t *testing.T, admission domain.ExecutionAdmission) inputFilesFixture {
	t.Helper()
	f.record(t, admission)
	if err := f.store.Read(t.Context(), func(tx *store.ReadTx) error {
		run, err := tx.GetRun(t.Context(), f.run.ID)
		f.binding.run = run
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// An implementer resolves its class from the task's requirement, then the
// project's setting, then the cordon. A cordoned admission records the
// host's open network and the selected image, and the store accepts it; a
// warded one is placed on the ward as before (#3472).
func TestWriterAdmissionResolvesTheWriterClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		project    *domain.RunnerBackendClass
		taskWarded bool
		cordoned   bool
	}{
		{name: "no setting", cordoned: true},
		{name: "cordoned project", project: new(domain.BackendCordonedHostProcess), cordoned: true},
		{name: "warded project", project: new(domain.BackendFreshVMReadOnlyVolumeHandoff)},
		{name: "warded task", project: new(domain.BackendCordonedHostProcess), taskWarded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			f.setProjectWriterClass(tc.project)
			if tc.taskWarded {
				f.requireTaskWarded(t)
			}
			admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil || !admitted {
				t.Fatalf("admit = %t, %v", admitted, err)
			}
			wantBackend, wantEgress := stageInputBackend{}.Name(), domain.EgressProviderOnly
			if tc.cordoned {
				wantBackend, wantEgress = string(domain.BackendCordonedHostProcess), domain.EgressHostOpen
			}
			if admission.Backend != wantBackend || admission.EgressProfile != wantEgress {
				t.Fatalf("admission placed on %s with %s, want %s with %s",
					admission.Backend, admission.EgressProfile, wantBackend, wantEgress)
			}
			if admission.ImageRef != f.engine.admission.environment.ImageRef {
				t.Fatalf("admission image = %s, want the selected %s",
					admission.ImageRef, f.engine.admission.environment.ImageRef)
			}
			f.record(t, admission)
		})
	}
}

// A project with no project image pins its recipe binding on each
// admission, by value, and its writer resolves to the cordon; a warded
// project setting is refused at admission, naming the missing image (#3620).
func TestWriterAdmissionPinsTheRecipeBinding(t *testing.T) {
	t.Parallel()
	binding := domain.RecipeBinding{
		Repository: "owner/repo", RepositoryID: 1, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: domain.Digest("sha256:" + strings.Repeat("e", 64)),
	}
	// noImageProject stands in for the authority of a project that binds
	// its recipe with binding and has no image.
	noImageProject := func(e *Engine, class *domain.RunnerBackendClass) {
		base := e.admission.environment.Base
		e.projectAuthoritySource = FixedProjectAuthority(ProjectAuthority{
			Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef,
			WriterClass: class, RecipeBinding: &binding,
		})
	}
	f := newInputFilesFixture(t)
	f.composeCordon()
	noImageProject(f.engine, nil)
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.RecipeBinding == nil || *admission.RecipeBinding != binding || admission.RecipeBinding == &binding {
		t.Fatalf("admission recipe binding = %+v, want a copy of %+v", admission.RecipeBinding, binding)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("admission placed on %s, want the cordon", admission.Backend)
	}
	// The composition selects no image, so the admission names the static
	// one, which for such a project is the agent base.
	if agentBase := f.engine.admission.environment.ImageRef; admission.ImageRef != agentBase {
		t.Fatalf("admission image = %s, want the agent base %s", admission.ImageRef, agentBase)
	}
	f.record(t, admission)

	warded := newInputFilesFixture(t)
	warded.composeCordon()
	noImageProject(warded.engine, new(domain.BackendFreshVMReadOnlyVolumeHandoff))
	if _, _, err := warded.admitAs(t, domain.RoleImplementer); !errors.Is(err, domain.ErrWardedWithoutProjectImage) {
		t.Fatalf("warded project with no image: admit err = %v, want ErrWardedWithoutProjectImage", err)
	}
}

// The specifier has no writer class: it runs on the ward even where a
// writer would resolve to a cordon this daemon lacks.
func TestSpecifierAdmissionResolvesNoWriterClass(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectWriterClass(nil)
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	admission, admitted, err := f.admitAs(t, domain.RoleSpecifier)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.Backend != (stageInputBackend{}).Name() {
		t.Fatalf("specifier placed on %s", admission.Backend)
	}
}

// With no image selection, as in the composition of a project with no
// project image, an unattended specifier runs on the static agent base and
// is bound to that image's proof: a ward that proves only a project image
// holds it.
func TestSpecifierAdmissionNeedsTheStaticImagesProof(t *testing.T) {
	t.Parallel()
	for _, proved := range []bool{true, false} {
		f := newInputFilesFixture(t)
		env := &f.engine.admission.environment
		env.OperatingMode, env.ReviewConfigurationDigest = domain.ModeUnattended, "sha256:review-config"
		seedUnattendedAdmissionTrust(t, f.store, env.Base)
		ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
		backend := imageBoundBackend{
			RunnerBackend: execfake.RunnerBackend{
				BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff), Caps: exec.NewCapabilitySet(ceiling...),
			},
			proved: []string{"ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)},
		}
		if proved {
			backend.proved = append(backend.proved, string(env.ImageRef))
		}
		f.engine.admission.backend = backend
		f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
		admission, admitted, err := f.admitAs(t, domain.RoleSpecifier)
		if !proved {
			if admitted || !errors.Is(err, ErrImageNotProved) {
				t.Fatalf("unproved agent base: admit = %t, %v; want ErrImageNotProved", admitted, err)
			}
			continue
		}
		if err != nil || !admitted || admission.ImageRef != env.ImageRef ||
			admission.BackendConfigurationDigest != backend.digestFor(string(env.ImageRef)) {
			t.Fatalf("admit = %+v, %t, %v; want the agent base under its own proof", admission, admitted, err)
		}
	}
}

// A writer resolved to the cordon holds only its own invocation under
// backend_not_conformant when the daemon composed no cordon, or one with no
// current proof under unattended. It never falls back to the ward.
func TestCordonedWriterHoldsWithoutAProvenCordon(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		compose bool
		mode    domain.OperatingMode
	}{
		{name: "no cordon", mode: domain.ModeAttendedDev},
		{name: "unproven cordon", compose: true, mode: domain.ModeUnattended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.setProjectWriterClass(nil)
			if tc.compose {
				f.composeCordon()
			}
			f.engine.admission.environment.OperatingMode = tc.mode
			_, admitted, err := f.admitAs(t, domain.RoleImplementer)
			if admitted || !errors.Is(err, ErrCordonNotConformant) {
				t.Fatalf("admit = %t, %v; want ErrCordonNotConformant", admitted, err)
			}
			if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldBackendNotConformant {
				t.Fatalf("hold reason = %q, %t; want backend_not_conformant", reason, ok)
			}
			// Dispatch checks the invocation hold before the pass refusal
			// store.ErrBackendNotConformant also matches.
			if !invocationDispatchHold(err) {
				t.Fatal("the refusal does not hold only its own invocation")
			}
		})
	}
}

// boundCordon is a cordon whose configuration digest is digest, so two
// hosts' cordons declaring the same capabilities bind different proofs.
type boundCordon struct {
	execfake.RunnerBackend
	digest domain.Digest
}

func (c boundCordon) ConfigurationDigest() domain.Digest { return c.digest }

// A cordoned writer is offered on every host whose cordon clears the class's
// floor, in host id order, each offer binding its own host's configuration
// digest and declared capabilities; a host whose cordon declares less is
// named as refused, for placement to record as proof_not_current (#2166).
func TestCordonedWriterIsOfferedOnEachHostItsCordonClears(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectWriterClass(nil)
	env := &f.engine.admission.environment
	env.OperatingMode, env.ReviewConfigurationDigest = domain.ModeUnattended, "sha256:review-config"
	seedUnattendedAdmissionTrust(t, f.store, env.Base)
	daemon := execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess),
		Caps:        exec.NewCapabilitySet(domain.CordonedCapabilities()...),
	}
	studio := boundCordon{RunnerBackend: daemon, digest: domain.Digest("sha256:" + strings.Repeat("5", 64))}
	below := execfake.RunnerBackend{BackendName: string(domain.BackendCordonedHostProcess)}
	f.engine.admission.cordons = map[domain.ExecutionHostID]hostCordon{
		domain.DaemonHostID: {backend: daemon, configurationDigest: daemon.ConfigurationDigest()},
		"a-studio":          {backend: studio, configurationDigest: studio.ConfigurationDigest()},
		"b-studio":          {backend: below, configurationDigest: below.ConfigurationDigest()},
	}
	offers, _, admitted, err := f.engine.admitAttemptOffers(t.Context(), f.binding, f.stage, f.binding.invocation.ID)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if want := map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
		"b-studio": {domain.ExecutionHostProofNotCurrent},
	}; !reflect.DeepEqual(offers.Closed, want) {
		t.Fatalf("closed hosts = %v, want b-studio alone, proof_not_current", offers.Closed)
	}
	want := []struct {
		host   domain.ExecutionHostID
		digest domain.Digest
	}{{"a-studio", studio.ConfigurationDigest()}, {domain.DaemonHostID, daemon.ConfigurationDigest()}}
	if len(offers.Admissions) != len(want) {
		t.Fatalf("%d offers, want %d", len(offers.Admissions), len(want))
	}
	for i, offer := range offers.Admissions {
		if offer.Host() != want[i].host || offer.BackendConfigurationDigest != want[i].digest ||
			!slices.Equal(offer.Capabilities, domain.NewCapabilitySnapshot(domain.CordonedCapabilities()...)) {
			t.Fatalf("offer %d on %s binds %s with %v, want %s binding %s with the class's capabilities",
				i, offer.Host(), offer.BackendConfigurationDigest, offer.Capabilities, want[i].host, want[i].digest)
		}
	}

	// With every host's cordon below the floor the writer holds as unproven.
	for host := range f.engine.admission.cordons {
		f.engine.admission.cordons[host] = hostCordon{backend: below, configurationDigest: below.ConfigurationDigest()}
	}
	if _, _, admitted, err := f.engine.admitAttemptOffers(
		t.Context(), f.binding, f.stage, f.binding.invocation.ID,
	); admitted || !errors.Is(err, ErrCordonNotConformant) {
		t.Fatalf("admit with no host's cordon at the floor = %t, %v; want ErrCordonNotConformant", admitted, err)
	}
}

// The run's first writer admission fixes its class: a remediation round
// and an operator-feedback turn follow it, and a later admission whose
// settings now resolve another class is refused with one notice.
// TestReadmissionKeepsACordonedAdmissionsClass drives the same refusal
// through re-admission.
func TestLaterWriterAdmissionsFollowTheRunsFirstWriterClass(t *testing.T) {
	t.Parallel()
	for _, first := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendFreshVMReadOnlyVolumeHandoff,
	} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			f.setProjectWriterClass(new(first))
			admission, _, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			f = f.recordFirstWriter(t, admission)

			remediation, _, err := f.admitAs(t, domain.RoleRemediator)
			if err != nil || remediation.Backend != admission.Backend {
				t.Fatalf("remediation admitted on %s, %v; want the first writer's %s",
					remediation.Backend, err, admission.Backend)
			}
			feedback := f.binding
			feedbackID := domain.InvocationID("inv-feedback-1")
			feedback.invocation.ID = feedbackID
			stage := domain.Stage{ID: operatorFeedbackStageID(feedbackID), RunID: f.run.ID, Name: productionStageName}
			turn, _, _, err := f.engine.admitAttempt(t.Context(), feedback, stage, feedbackID)
			if err != nil || turn.Backend != admission.Backend {
				t.Fatalf("feedback turn admitted on %s, %v; want the first writer's %s",
					turn.Backend, err, admission.Backend)
			}

			other := domain.BackendFreshVMReadOnlyVolumeHandoff
			if first == other {
				other = domain.BackendCordonedHostProcess
			}
			f.setProjectWriterClass(new(other))
			for range 2 {
				_, admitted, err := f.admitAs(t, domain.RoleRemediator)
				if admitted || !errors.Is(err, ErrWriterClassChanged) {
					t.Fatalf("admit after the change = %t, %v; want ErrWriterClassChanged", admitted, err)
				}
				if reason, ok := dispatchHoldReason(err); !ok || reason != domain.HoldBackendNotConformant ||
					!invocationDispatchHold(err) {
					t.Fatalf("hold = %q, %t; want an invocation hold under backend_not_conformant", reason, ok)
				}
			}
			for occurrence, want := range []bool{true, false} {
				_, found, err := readProductionQuarantineItem(t.Context(), f.store,
					productionQuarantineOccurrenceID(writerClassChangedPrefix, f.run.ID, occurrence+1))
				if err != nil || found != want {
					t.Fatalf("notice %d found %t, %v; want %t", occurrence+1, found, err, want)
				}
			}

			f.setProjectWriterClass(new(first))
			if _, _, err := f.admitAs(t, domain.RoleRemediator); err != nil {
				t.Fatalf("admit after the setting was restored: %v", err)
			}
		})
	}
}

// A cordoned writer can't receive attached files, so its admission is
// refused as undeliverable, naming the warded setting, before anything is
// recorded; a warded writer receives them as before.
func TestCordonedWriterRefusesAttachments(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.composeCordon()
	f.setProjectWriterClass(nil)
	f.putTaskAttachments(t, []domain.TaskAttachment{
		taskAttachment("notes.txt", domain.TaskAttachmentMediaOctetStream, []byte("notes")),
	})
	_, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if admitted || !errors.Is(err, errOperatorInputsUndeliverable) {
		t.Fatalf("admit = %t, %v; want the attachments refused", admitted, err)
	}
	f.setProjectWriterClass(new(domain.BackendFreshVMReadOnlyVolumeHandoff))
	if _, _, err := f.admitAs(t, domain.RoleImplementer); err != nil {
		t.Fatalf("warded admit: %v", err)
	}
}

// unboundCordon is a cordon whose configuration names no topology.
type unboundCordon struct{ execfake.RunnerBackend }

func (unboundCordon) ConfigurationDigest() domain.Digest {
	return domain.UnboundBackendConfigurationDigest
}

// WithCordonedWriters composes only cordons by their class name, each on a
// named host, after WithAdmission, and under unattended only ones whose
// configuration digest binds, since that digest is the proof admission
// records. One unusable cordon refuses them all.
func TestWithCordonedWritersRefusesAnUnusableCordon(t *testing.T) {
	t.Parallel()
	cordon := execfake.RunnerBackend{BackendName: string(domain.BackendCordonedHostProcess)}
	admitterIn := func(mode domain.OperatingMode) *admitter {
		return &admitter{environment: AdmissionEnvironment{OperatingMode: mode}}
	}
	on := func(host domain.ExecutionHostID, backend exec.ConfigurationBoundBackend) map[domain.ExecutionHostID]exec.ConfigurationBoundBackend {
		return map[domain.ExecutionHostID]exec.ConfigurationBoundBackend{host: backend, "a-studio": cordon}
	}
	for _, tc := range []struct {
		name      string
		cordons   map[domain.ExecutionHostID]exec.ConfigurationBoundBackend
		admission *admitter
	}{
		{name: "no backend", admission: admitterIn(domain.ModeAttendedDev)},
		{name: "nil backend", cordons: on(domain.DaemonHostID, nil), admission: admitterIn(domain.ModeAttendedDev)},
		{name: "no host", cordons: on("", cordon), admission: admitterIn(domain.ModeAttendedDev)},
		{name: "ward backend", cordons: on(domain.DaemonHostID, execfake.RunnerBackend{
			BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff),
		}), admission: admitterIn(domain.ModeAttendedDev)},
		{name: "admission not configured", cordons: on(domain.DaemonHostID, cordon)},
		{
			name: "unbound digest under unattended", cordons: on(domain.DaemonHostID, unboundCordon{cordon}),
			admission: admitterIn(domain.ModeUnattended),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := &Engine{admission: tc.admission}
			if err := WithCordonedWriters(tc.cordons)(e); err == nil {
				t.Fatal("WithCordonedWriters accepted the cordons")
			}
			if tc.admission != nil && tc.admission.cordons != nil {
				t.Fatal("a refused cordon was composed")
			}
		})
	}

	for _, tc := range []struct {
		cordon exec.ConfigurationBoundBackend
		mode   domain.OperatingMode
	}{
		{cordon: cordon, mode: domain.ModeUnattended},
		{cordon: unboundCordon{cordon}, mode: domain.ModeAttendedDev},
	} {
		e := &Engine{admission: admitterIn(tc.mode)}
		if err := WithCordonedWriters(on(domain.DaemonHostID, tc.cordon))(e); err != nil {
			t.Fatalf("%s: %v", tc.mode, err)
		}
		if got := e.admission.cordons[domain.DaemonHostID]; got.backend == nil ||
			got.configurationDigest != tc.cordon.ConfigurationDigest() || len(e.admission.cordons) != 2 {
			t.Fatalf("%s: cordons not composed with their digests", tc.mode)
		}
	}
}

// A stale cordoned admission is checked against the cordon's running
// digest, never the ward's, and re-admitted only through the run's pin:
// when the cordon is reconfigured and the project now sets warded, the
// re-admission is refused and nothing is superseded; once both are
// restored, the attempt starts under its own admission (#3472).
func TestReadmissionKeepsACordonedAdmissionsClass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	c.engine.driver = &failFirstStart{StageDriver: c.engine.driver}
	if _, err := c.engine.Reconcile(ctx); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	storedAdmission := func() (domain.ExecutionAdmission, int) {
		t.Helper()
		var (
			admission  domain.ExecutionAdmission
			superseded []domain.ExecutionAdmission
		)
		if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			if admission, err = tx.GetExecutionAdmissionRecord(ctx, c.id); err != nil {
				return err
			}
			superseded, err = tx.ListSupersededExecutionAdmissions(ctx, c.id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return admission, len(superseded)
	}
	stale, _ := storedAdmission()
	if stale.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("the stale admission is placed on %s, want the cordon", stale.Backend)
	}

	reconfigured := domain.Digest("sha256:" + strings.Repeat("7", 64))
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: reconfigured, Capabilities: domain.CordonedCapabilities(),
		ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.engine.admission.cordons[domain.DaemonHostID] = hostCordon{backend: c.cordon, configurationDigest: reconfigured}
	setWriterClass(c.engine, new(domain.BackendFreshVMReadOnlyVolumeHandoff))
	if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 0 {
		t.Fatalf("dispatch = %d, %v; want the pass to continue with nothing started", started, err)
	}
	if _, started := c.driver.StartSpec(c.id); started {
		t.Fatal("a re-admission that changes the run's writer class started")
	}
	if hold := storedRunHold(t, c.store, c.runID); hold == nil || hold.Reason != domain.HoldBackendNotConformant {
		t.Fatalf("hold = %+v, want backend_not_conformant", hold)
	}
	if got, superseded := storedAdmission(); got.ID != stale.ID || superseded != 0 {
		t.Fatalf("stored admission %s with %d superseded, want the stale %s alone", got.ID, superseded, stale.ID)
	}

	c.engine.admission.cordons = daemonCordon(c.cordon)
	setWriterClass(c.engine, nil)
	if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 1 {
		t.Fatalf("dispatch = %d, %v; want the attempt started", started, err)
	}
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.AdmissionID != stale.ID {
		t.Fatalf("started %t under admission %s, want the stale %s", started, spec.AdmissionID, stale.ID)
	}
	if _, superseded := storedAdmission(); superseded != 0 {
		t.Fatalf("an admission bound to the running cordon was superseded %d times", superseded)
	}
}

// A stale cordoned admission is checked against its own host's running
// digest, and its re-admission is placed again: when the daemon host's
// cordon is reconfigured and only a-studio proves its cordon, the attempt
// is superseded onto a-studio and starts there, binding that host's digest
// (#2166).
func TestReadmissionPlacesACordonedAttemptAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	c.engine.driver = &failFirstStart{StageDriver: c.engine.driver}
	if _, err := c.engine.Reconcile(ctx); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	var stale domain.ExecutionAdmission
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stale, err = tx.GetExecutionAdmissionRecord(ctx, c.id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stale.Host() != domain.DaemonHostID {
		t.Fatalf("the stale admission is on %q, want the daemon's host", stale.Host())
	}

	studio := boundCordon{RunnerBackend: c.cordon, digest: domain.Digest("sha256:" + strings.Repeat("5", 64))}
	account := "runner"
	proof, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: domain.BackendCordonedHostProcess, Outcome: domain.ConformancePassed,
		ConfigurationDigest: studio.ConfigurationDigest(), Capabilities: domain.CordonedCapabilities(),
		ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AddExecutionHost(ctx, domain.ExecutionHost{
			ID: "a-studio", Name: "a-studio", RunAccount: domain.HostRunAccount{Name: &account},
			Reach:      &domain.HostReach{Address: "a-studio.local", HostKey: "ssh-ed25519 AAAA"},
			Conditions: []domain.HostObservedCondition{},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(ctx, "a-studio", proof)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.engine.admission.cordons = map[domain.ExecutionHostID]hostCordon{
		domain.DaemonHostID: {backend: c.cordon, configurationDigest: domain.Digest("sha256:" + strings.Repeat("7", 64))},
		"a-studio":          {backend: studio, configurationDigest: studio.ConfigurationDigest()},
	}
	if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 1 {
		t.Fatalf("dispatch = %d, %v; want the re-admitted attempt started", started, err)
	}
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.AdmissionID == stale.ID || spec.ExecutionHostID != "a-studio" {
		t.Fatalf("started %t under admission %s on %q, want a fresh admission on a-studio",
			started, spec.AdmissionID, spec.ExecutionHostID)
	}
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		fresh, err := tx.GetExecutionAdmissionRecord(ctx, c.id)
		if err == nil && fresh.BackendConfigurationDigest != studio.ConfigurationDigest() {
			t.Errorf("fresh admission binds %s, want a-studio's %s",
				fresh.BackendConfigurationDigest, studio.ConfigurationDigest())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// Every class but the cordon makes one offer, on the daemon's host, even
// when another host composes a cordon: a warded writer and a specifier
// record the daemon's host (#2166).
func TestNonCordonedAdmissionsAreOfferedOnTheDaemonsHostAlone(t *testing.T) {
	t.Parallel()
	for _, role := range []domain.RoleName{domain.RoleImplementer, domain.RoleSpecifier} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			cordon := execfake.RunnerBackend{BackendName: string(domain.BackendCordonedHostProcess)}
			f.engine.admission.cordons = map[domain.ExecutionHostID]hostCordon{
				domain.DaemonHostID: {backend: cordon, configurationDigest: cordon.ConfigurationDigest()},
				"a-studio":          {backend: cordon, configurationDigest: cordon.ConfigurationDigest()},
			}
			f.requireTaskWarded(t)
			if role == domain.RoleSpecifier {
				f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
			}
			stage, invocationID := f.stage, f.binding.invocation.ID
			binding := f.binding
			if role == domain.RoleSpecifier {
				runID := binding.run.ID
				stage = domain.Stage{ID: specificationStageID(runID), RunID: runID, Name: specificationStageName}
				invocation, err := domain.NewAgentInvocation(specificationInvocationID(runID, 1), nil,
					binding.invocation.ConversationID, binding.invocation.ThroughSequence)
				if err != nil {
					t.Fatal(err)
				}
				binding.invocation, invocationID = invocation, invocation.ID
			}
			offers, _, admitted, err := f.engine.admitAttemptOffers(t.Context(), binding, stage, invocationID)
			if err != nil || !admitted {
				t.Fatalf("admit = %t, %v", admitted, err)
			}
			if len(offers.Admissions) != 1 || len(offers.Closed) != 0 {
				t.Fatalf("%d offers and closed %v, want one offer and no closed host",
					len(offers.Admissions), offers.Closed)
			}
			if got := offers.Admissions[0]; got.Host() != domain.DaemonHostID ||
				got.Backend == string(domain.BackendCordonedHostProcess) {
				t.Fatalf("offer on %s with backend %s, want the daemon's host off the cordon", got.Host(), got.Backend)
			}
		})
	}
}

// A cordoned writer whose only host is under memory pressure waits under
// cordoned_launch_cap with the pressure in the hold's fact, and the next pass
// after the pressure clears admits it with no operator action (#3423).
func TestCordonedWriterWaitsOutMemoryPressure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	setDaemonHostCondition(t, c.store, domain.ExecutionHostMemoryPressure, *c.now)
	if _, err := c.engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	want := domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{{
		HostID:     domain.DaemonHostID,
		Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostMemoryPressure},
	}}}
	hold := storedRunHold(t, c.store, c.runID)
	if hold == nil || hold.Reason != domain.HoldCordonedLaunchCap || hold.CordonedLaunch == nil ||
		!reflect.DeepEqual(*hold.CordonedLaunch, want) {
		t.Fatalf("hold = %+v, want cordoned_launch_cap naming %+v", hold, want)
	}
	if _, started := c.driver.StartSpec(c.id); started {
		t.Fatal("a cordoned writer started on a pressured host")
	}
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(ctx, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("started = %t on %q, want the daemon's host once the pressure cleared", started, spec.ExecutionHostID)
	}
	if hold := storedRunHold(t, c.store, c.runID); hold != nil {
		t.Fatalf("hold after the start = %+v", hold)
	}
}

// A recorded cordoned writer whose start was refused gave its place back, so
// starting it again takes a new one: while its host is under memory pressure
// it waits under cordoned_launch_cap, outside the cordoned launch order, and
// starts under its stored admission once the pressure clears (#3423).
func TestReleasedCordonedWriterWaitsOutMemoryPressure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	c.engine.driver = &failFirstStart{StageDriver: c.engine.driver}
	if _, err := c.engine.Reconcile(ctx); err == nil {
		t.Fatal("the injected start failure did not surface")
	}
	setDaemonHostCondition(t, c.store, domain.ExecutionHostMemoryPressure, *c.now)
	if _, err := c.engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, started := c.driver.StartSpec(c.id); started {
		t.Fatal("a released cordoned writer started on a pressured host")
	}
	want := domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{{
		HostID:     domain.DaemonHostID,
		Conditions: []domain.ExecutionHostCondition{domain.ExecutionHostMemoryPressure},
	}}}
	hold := storedRunHold(t, c.store, c.runID)
	if hold == nil || hold.Reason != domain.HoldCordonedLaunchCap || hold.CordonedLaunch == nil ||
		!reflect.DeepEqual(*hold.CordonedLaunch, want) {
		t.Fatalf("hold = %+v, want cordoned_launch_cap naming %+v", hold, want)
	}
	var waiting bool
	if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		_, _, waiting, err = tx.LaunchWait(ctx, c.id)
		return err
	}); err != nil || waiting {
		t.Fatalf("waiting in the cordoned launch order = %t, %v; want outside it", waiting, err)
	}
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(ctx, domain.DaemonHostID, domain.ExecutionHostMemoryPressure)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, started := c.driver.StartSpec(c.id); !started {
		t.Fatal("the released cordoned writer didn't start once the pressure cleared")
	}
	if hold := storedRunHold(t, c.store, c.runID); hold != nil {
		t.Fatalf("hold after the start = %+v", hold)
	}
}

// A cordoned writer is offered on each named host whose gate is composed and
// whose newest proof of the configuration it last named passed at the class's
// floor, binding that digest and that proof, beside the daemon's own offer and
// without it. Each other composed host is closed as proof_not_current, and a
// host with no gate, or whose record is gone, is neither (#3784).
func TestCordonedWriterIsOfferedOnEachProvenNamedHost(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	var (
		named   = agentTestDigest("5")
		moved   = agentTestDigest("6")
		floor   = domain.CordonedCapabilities()
		below   = domain.NewCapabilitySnapshot(floor[1:]...)
		digests = map[domain.ExecutionHostID]domain.Digest{
			"below": named, "moved": moved, "other": named, "proven": named, "removed": named, "uncomposed": named,
		}
	)
	daemon := execfake.RunnerBackend{BackendName: string(class), Caps: exec.NewCapabilitySet(floor...)}
	for name, cordons := range map[string]map[domain.ExecutionHostID]hostCordon{
		"daemon proven":      daemonCordon(daemon),
		"daemon below floor": daemonCordon(execfake.RunnerBackend{BackendName: string(class)}),
		"no daemon cordon":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.setProjectWriterClass(nil)
			env := &f.engine.admission.environment
			env.OperatingMode, env.ReviewConfigurationDigest = domain.ModeUnattended, "sha256:review-config"
			seedUnattendedAdmissionTrust(t, f.store, env.Base)
			f.engine.admission.cordons = cordons
			f.engine.admission.hostConfiguration = func(
				host domain.ExecutionHostID, got domain.RunnerBackendClass,
			) domain.Digest {
				if got != class {
					return ""
				}
				return digests[host]
			}
			composed := []domain.ExecutionHostID{"silent", "removed", "proven", "other", "moved", "below"}
			if err := WithNamedHosts(composed)(f.engine); err != nil {
				t.Fatal(err)
			}
			for _, host := range []domain.ExecutionHostID{
				"below", "moved", "other", "proven", "silent", "uncomposed",
			} {
				addRunnerHost(t, f.store, host)
			}
			proveHost(t, f.store, "below", class, named, below)
			proveHost(t, f.store, "moved", class, named, floor)
			proveHost(t, f.store, "proven", class, named, floor)
			proveHost(t, f.store, "silent", class, named, floor)
			proveHost(t, f.store, "uncomposed", class, named, floor)

			offers, _, admitted, err := f.engine.admitAttemptOffers(
				t.Context(), f.binding, f.stage, f.binding.invocation.ID)
			if err != nil || !admitted {
				t.Fatalf("admit = %t, %v", admitted, err)
			}
			unproven := []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
			closed := map[domain.ExecutionHostID][]domain.ExecutionHostCondition{
				"below": unproven, "moved": unproven, "other": unproven, "silent": unproven,
			}
			want := map[domain.ExecutionHostID]domain.Digest{"proven": named}
			switch name {
			case "daemon proven":
				want[domain.DaemonHostID] = daemon.ConfigurationDigest()
			case "daemon below floor":
				closed[domain.DaemonHostID] = unproven
			}
			if !reflect.DeepEqual(offers.Closed, closed) {
				t.Errorf("closed = %v, want %v", offers.Closed, closed)
			}
			got := make(map[domain.ExecutionHostID]domain.Digest)
			for _, offer := range offers.Admissions {
				got[offer.Host()] = offer.BackendConfigurationDigest
				if !slices.Equal(offer.Capabilities, domain.NewCapabilitySnapshot(floor...)) {
					t.Errorf("offer on %s declares %v, want the proof's %v", offer.Host(), offer.Capabilities, floor)
				}
				// The start authority reads what the offer binds.
				if running := f.engine.admission.runningConfigurationDigest(
					offer.Host(), offer.Backend, offer.ImageRef); running != offer.BackendConfigurationDigest {
					t.Errorf("%s runs %s, the offer binds %s", offer.Host(), running, offer.BackendConfigurationDigest)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("offers = %v, want %v", got, want)
			}

			// With no host left to offer, the writer still holds as unproven.
			if name != "daemon proven" {
				delete(f.engine.admission.cordons, domain.DaemonHostID)
				f.engine.admission.namedHosts = []domain.ExecutionHostID{"silent"}
				_, _, admitted, err := f.engine.admitAttemptOffers(
					t.Context(), f.binding, f.stage, f.binding.invocation.ID)
				if reason, ok := dispatchHoldReason(err); admitted || !ok || reason != domain.HoldBackendNotConformant ||
					!invocationDispatchHold(err) {
					t.Errorf("with no proven host: admit = %t, %v; want backend_not_conformant", admitted, err)
				}
			}
		})
	}
}

// Under attended_dev a cordoned offer on a named host binds neither a digest
// nor a proof, as one on the daemon's host needs none.
func TestAttendedCordonedOfferOnANamedHostBindsNoProof(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectWriterClass(nil)
	addRunnerHost(t, f.store, "studio")
	f.engine.admission.namedHosts = []domain.ExecutionHostID{"studio"}
	f.engine.admission.hostConfiguration = func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
		return agentTestDigest("5")
	}
	admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) || admission.Host() != "studio" ||
		admission.BackendConfigurationDigest != "" || len(admission.Capabilities) != 0 {
		t.Fatalf("admission = %s on %s binding %q with %v, want the cordon on studio binding neither",
			admission.Backend, admission.Host(), admission.BackendConfigurationDigest, admission.Capabilities)
	}
	f.record(t, admission)
}

// A pass starts a cordoned writer on a proven named host while the daemon's
// host is full, unproven, or composes no cordon (#3784).
func TestCordonedWriterStartsOnANamedHostWhenTheDaemonsHostCant(t *testing.T) {
	t.Parallel()
	for _, daemon := range []string{"full", "unproven", "not composed"} {
		t.Run(daemon, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newCordonedImplementer(t)
			digest := agentTestDigest("5")
			addRunnerHost(t, c.store, "studio")
			proveHost(t, c.store, "studio", domain.BackendCordonedHostProcess, digest, domain.CordonedCapabilities())
			c.engine.admission.namedHosts = []domain.ExecutionHostID{"studio"}
			c.engine.admission.hostConfiguration = func(
				host domain.ExecutionHostID, _ domain.RunnerBackendClass,
			) domain.Digest {
				if host != "studio" {
					return ""
				}
				return digest
			}
			switch daemon {
			case "full":
				if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
					one := 1
					if _, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, &one); err != nil {
						return err
					}
					_, err := tx.AdmitCordonedCheck(ctx, domain.CordonedCheckAdmission{
						InvocationID: "verify-other", RunID: "specification-run",
						IsolationClass:  domain.BackendCordonedHostProcess,
						ExecutionHostID: domain.DaemonHostID, BackendConfigurationDigest: c.cordon.ConfigurationDigest(),
						OperatingMode: domain.ModeUnattended, Commands: 1, AdmittedAt: *c.now,
					}, domain.CordonedCapabilities())
					return err
				}); err != nil {
					t.Fatal(err)
				}
			case "unproven":
				c.engine.admission.cordons = daemonCordon(boundCordon{
					RunnerBackend: c.cordon, digest: agentTestDigest("7"),
				})
			case "not composed":
				c.engine.admission.cordons = nil
			}
			if _, err := c.engine.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			spec, started := c.driver.StartSpec(c.id)
			if !started || spec.RunnerClass != domain.BackendCordonedHostProcess || spec.ExecutionHostID != "studio" {
				t.Fatalf("started %t as %q on %q, want the cordon on studio; hold %+v",
					started, spec.RunnerClass, spec.ExecutionHostID, storedRunHold(t, c.store, c.runID))
			}
			if err := c.store.Read(ctx, func(tx *store.ReadTx) error {
				admission, err := tx.GetExecutionAdmissionRecord(ctx, c.id)
				if err == nil && admission.BackendConfigurationDigest != digest {
					t.Errorf("admission binds %s, want studio's %s", admission.BackendConfigurationDigest, digest)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWithNamedHostsRefusesAHostThatIsNotNamed(t *testing.T) {
	t.Parallel()
	if err := WithNamedHosts([]domain.ExecutionHostID{"studio"})(&Engine{}); err == nil {
		t.Error("accepted named hosts with no admission configured")
	}
	for _, host := range []domain.ExecutionHostID{"", domain.DaemonHostID} {
		e := &Engine{admission: &admitter{}}
		if err := WithNamedHosts([]domain.ExecutionHostID{"studio", host})(e); err == nil || e.admission.namedHosts != nil {
			t.Errorf("accepted %q: %v, composed %v", host, err, e.admission.namedHosts)
		}
	}
}
