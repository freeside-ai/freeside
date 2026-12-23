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

func (f inputFilesFixture) composeCordon(caps ...exec.Capability) {
	cordon := execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess), Caps: exec.NewCapabilitySet(caps...),
	}
	f.engine.admission.cordons = daemonCordon(cordon)
	f.engine.simulatesWard = false
}

func daemonCordon(cordon exec.ConfigurationBoundBackend) map[domain.ExecutionHostID]hostCordon {
	return map[domain.ExecutionHostID]hostCordon{
		domain.DaemonHostID: {backend: cordon, configurationDigest: cordon.ConfigurationDigest()},
	}
}

func (f inputFilesFixture) setProjectExecutionMode(mode *domain.ExecutionMode) {
	setExecutionMode(f.engine, mode)
}

func (f inputFilesFixture) requireTaskWarded(t *testing.T) {
	t.Helper()
	if err := f.store.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		return tx.SetTaskExecutionMode(t.Context(), domain.TaskExecutionMode{
			TaskID: f.taskID, Mode: domain.ExecutionModeWard,
			SetBy: "cli:operator", SetAt: agentTestAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
}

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

func TestWriterAdmissionResolvesTheWriterClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		project    *domain.ExecutionMode
		taskWarded bool
		cordoned   bool
	}{
		{name: "no setting", cordoned: true},
		{name: "cordoned project", project: new(domain.ExecutionModeCordoned), cordoned: true},
		{name: "warded project", project: new(domain.ExecutionModeWard)},
		{name: "warded task", project: new(domain.ExecutionModeCordoned), taskWarded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			f.setProjectExecutionMode(tc.project)
			if tc.taskWarded {
				f.requireTaskWarded(t)
			}
			if !tc.cordoned {
				f.refuseRetiredWard(t, domain.RoleImplementer)
				return
			}
			admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil || !admitted {
				t.Fatalf("admit = %t, %v", admitted, err)
			}
			wantBackend, wantEgress := string(domain.BackendCordonedHostProcess), domain.EgressHostOpen
			if admission.Backend != wantBackend || admission.EgressProfile != wantEgress {
				t.Fatalf("admission placed on %s with %s, want %s with %s",
					admission.Backend, admission.EgressProfile, wantBackend, wantEgress)
			}
			if *admission.ImageRef != f.engine.admission.environment.ImageRef {
				t.Fatalf("admission image = %s, want the selected %s",
					*admission.ImageRef, f.engine.admission.environment.ImageRef)
			}
			f.record(t, admission)
		})
	}
}

func TestWriterAdmissionPinsTheRecipeBinding(t *testing.T) {
	t.Parallel()
	binding := domain.RecipeBinding{
		Repository: "owner/repo", RepositoryID: 1, CommitSHA: strings.Repeat("c", 40),
		RecipeDigest: domain.Digest("sha256:" + strings.Repeat("e", 64)),
	}
	noImageProject := func(e *Engine, mode *domain.ExecutionMode) {
		base := e.admission.environment.Base
		e.projectAuthoritySource = FixedProjectAuthority(ProjectAuthority{
			Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef,
			ExecutionMode: mode, RecipeBinding: &binding,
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
	if admission.ImageRef != nil {
		t.Fatalf("admission image = %s, want none beside the bound recipe", *admission.ImageRef)
	}
	f.record(t, admission)

	warded := newInputFilesFixture(t)
	warded.composeCordon()
	noImageProject(warded.engine, new(domain.ExecutionModeWard))
	if _, _, err := warded.admitAs(t, domain.RoleImplementer); !errors.Is(err, domain.ErrWardModeWithoutProjectImage) ||
		!errors.Is(err, domain.ErrWardRetired) {
		t.Fatalf("warded project with no image: admit err = %v, want ErrWardRetired over ErrWardModeWithoutProjectImage", err)
	}
}

func TestSpecifierAdmissionResolvesNoWriterClass(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectExecutionMode(nil)
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	admission, admitted, err := f.admitAs(t, domain.RoleSpecifier)
	if err != nil || !admitted {
		t.Fatalf("admit = %t, %v", admitted, err)
	}
	if admission.Backend != (stageInputBackend{}).Name() {
		t.Fatalf("specifier placed on %s", admission.Backend)
	}
}

func TestAdmissionWithoutAWardBackendRefusesOnlyWardedLaunches(t *testing.T) {
	t.Parallel()
	cordoned := newInputFilesFixture(t)
	cordoned.engine.admission.backend = nil
	cordoned.composeCordon()
	cordoned.setProjectExecutionMode(nil)
	admission, admitted, err := cordoned.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted {
		t.Fatalf("cordoned writer: admit = %t, %v", admitted, err)
	}
	if admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("cordoned writer placed on %s", admission.Backend)
	}

	warded := newInputFilesFixture(t)
	warded.engine.admission.backend = nil
	warded.setProjectExecutionMode(nil)
	warded.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	warded.refuseRetiredWard(t, domain.RoleSpecifier)
}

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
		if err != nil || !admitted || *admission.ImageRef != env.ImageRef ||
			admission.BackendConfigurationDigest != backend.digestFor(string(env.ImageRef)) {
			t.Fatalf("admit = %+v, %t, %v; want the agent base under its own proof", admission, admitted, err)
		}
	}
}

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
			f.setProjectExecutionMode(nil)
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
			if !invocationDispatchHold(err) {
				t.Fatal("the refusal does not hold only its own invocation")
			}
		})
	}
}

type boundCordon struct {
	execfake.RunnerBackend
	digest domain.Digest
}

func (c boundCordon) ConfigurationDigest() domain.Digest { return c.digest }

func TestCordonedWriterIsOfferedOnEachHostItsCordonClears(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectExecutionMode(nil)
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

	for host := range f.engine.admission.cordons {
		f.engine.admission.cordons[host] = hostCordon{backend: below, configurationDigest: below.ConfigurationDigest()}
	}
	if _, _, admitted, err := f.engine.admitAttemptOffers(
		t.Context(), f.binding, f.stage, f.binding.invocation.ID,
	); admitted || !errors.Is(err, ErrCordonNotConformant) {
		t.Fatalf("admit with no host's cordon at the floor = %t, %v; want ErrCordonNotConformant", admitted, err)
	}
}

func TestHostProcessWriterIsAdmittedWithItsAttachments(t *testing.T) {
	t.Parallel()
	for _, class := range []domain.RunnerBackendClass{
		domain.BackendCordonedHostProcess, domain.BackendUncordonedSimulatorHostProcess,
	} {
		t.Run(string(class), func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.composeCordon()
			f.setProjectExecutionMode(nil)
			if class == domain.BackendUncordonedSimulatorHostProcess {
				addRunnerHost(t, f.store, "studio")
				setUncordoned(f.engine, true, false)
			}
			notes := taskAttachment("notes.txt", domain.TaskAttachmentMediaOctetStream, []byte("notes"))
			f.putTaskAttachments(t, []domain.TaskAttachment{notes})
			admission, admitted, err := f.admitAs(t, domain.RoleImplementer)
			if err != nil || !admitted {
				t.Fatalf("admit = %t, %v; want the writer admitted with its attachment", admitted, err)
			}
			want := []domain.StageInputAttachment{{
				Digest: notes.Digest, Name: "task/notes.txt",
				MediaType: domain.TaskAttachmentMediaOctetStream, SizeBytes: notes.SizeBytes,
			}}
			if admission.Backend != string(class) || !slices.Equal(admission.StageInputs.Attachments, want) {
				t.Fatalf("admission = %s with %+v, want %s with %+v",
					admission.Backend, admission.StageInputs.Attachments, class, want)
			}
		})
	}
}

type unboundCordon struct{ execfake.RunnerBackend }

func (unboundCordon) ConfigurationDigest() domain.Digest {
	return domain.UnboundBackendConfigurationDigest
}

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

func (c cordonedImplementer) moveToWard(t *testing.T) execfake.RunnerBackend {
	t.Helper()
	setExecutionMode(c.engine, new(domain.ExecutionModeWard))
	ceiling, _ := domain.ProvableCapabilities(domain.BackendFreshVMReadOnlyVolumeHandoff)
	ward := execfake.RunnerBackend{
		BackendName: string(domain.BackendFreshVMReadOnlyVolumeHandoff), Caps: exec.NewCapabilitySet(ceiling...),
	}
	c.engine.admission.backend, c.engine.admission.backendConfigurationDigest = ward, ward.ConfigurationDigest()
	proveHost(t, c.store, domain.DaemonHostID, domain.BackendFreshVMReadOnlyVolumeHandoff, ward.ConfigurationDigest(), ceiling)
	return ward
}

func TestReadmissionMovesAStaleCordonedAdmissionToTheWardItsTaskMovedTo(t *testing.T) {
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
	ward := c.moveToWard(t)
	if started, err := c.engine.dispatchPendingInvocations(ctx); err != nil || started != 1 {
		t.Fatalf("dispatch = %d, %v; want the attempt started in the ward", started, err)
	}
	got, superseded := storedAdmission()
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.AdmissionID != got.ID || got.Backend != ward.Name() ||
		got.ExecutionMode != domain.ExecutionModeWard || superseded != 1 {
		t.Fatalf("started %t under %s; stored admission %s on %s in mode %q with %d superseded, "+
			"want one ward admission in place of the stale %s",
			started, spec.AdmissionID, got.ID, got.Backend, got.ExecutionMode, superseded, stale.ID)
	}
	if hold := storedRunHold(t, c.store, c.runID); hold != nil {
		t.Fatalf("hold = %+v, want none", hold)
	}
}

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

func TestCordonedWriterWaitsForAFreshProofOfItsHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	record := func(outcome domain.ConformanceOutcome, digest domain.Digest) {
		t.Helper()
		in := domain.BackendConformanceInput{
			Backend: domain.BackendCordonedHostProcess, Outcome: outcome, ConfigurationDigest: digest, ProvedAt: *c.now,
		}
		if outcome == domain.ConformancePassed {
			in.Capabilities = domain.CordonedCapabilities()
		}
		proof, err := domain.NewBackendConformance(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.RecordBackendConformance(ctx, domain.DaemonHostID, proof)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	reconcile := func() {
		t.Helper()
		if _, err := c.engine.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	record(domain.ConformanceFailed, c.cordon.ConfigurationDigest())
	setDaemonHostCondition(t, c.store, domain.ExecutionHostProofNotCurrent, *c.now)
	for range 2 {
		reconcile()
	}
	if _, started := c.driver.StartSpec(c.id); started {
		t.Fatal("a cordoned writer started on a host whose proof failed")
	}
	if hold := storedRunHold(t, c.store, c.runID); hold == nil {
		t.Fatal("the writer waits on a failed proof with no hold")
	}

	record(domain.ConformancePassed, agentTestDigest("7"))
	if err := c.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.ClearExecutionHostCondition(ctx, domain.DaemonHostID, domain.ExecutionHostProofNotCurrent)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if _, started := c.driver.StartSpec(c.id); started {
		t.Fatal("a cordoned writer started on a pass for another configuration")
	}

	record(domain.ConformancePassed, c.cordon.ConfigurationDigest())
	for range 2 {
		reconcile()
	}
	spec, started := c.driver.StartSpec(c.id)
	if !started || spec.ExecutionHostID != domain.DaemonHostID {
		t.Fatalf("started = %t on %q, want the daemon's host once its proof passed", started, spec.ExecutionHostID)
	}
}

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
			f.setProjectExecutionMode(nil)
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
				if running := f.engine.admission.runningConfigurationDigest(
					offer.Host(), offer.Backend, offer.ImageRef); running != offer.BackendConfigurationDigest {
					t.Errorf("%s runs %s, the offer binds %s", offer.Host(), running, offer.BackendConfigurationDigest)
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("offers = %v, want %v", got, want)
			}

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

func TestAttendedCordonedOfferOnANamedHostBindsNoProof(t *testing.T) {
	t.Parallel()
	f := newInputFilesFixture(t)
	f.setProjectExecutionMode(nil)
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
						OperatingMode: domain.ModeUnattended, Commands: 1, Places: 1, AdmittedAt: *c.now,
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
			if !started || spec.BackendClass != domain.BackendCordonedHostProcess || spec.ExecutionHostID != "studio" {
				t.Fatalf("started %t as %q on %q, want the cordon on studio; hold %+v",
					started, spec.BackendClass, spec.ExecutionHostID, storedRunHold(t, c.store, c.runID))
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

func moveProject(e *Engine, mode *domain.ExecutionMode) {
	base := e.admission.environment.Base
	e.projectAuthoritySource = FixedProjectAuthority(ProjectAuthority{
		Repo: base.Repo, RepositoryID: base.RepositoryID, BaseRef: base.BaseRef,
		ExecutionMode: mode, MovedToCordoned: true,
	})
}

func TestAMovedProjectsSpecifierRunsUnderTheCordonOnTheDaemonsHostOnly(t *testing.T) {
	t.Parallel()
	specification := domain.StageNameSpecification
	for _, tc := range []struct {
		name     string
		mode     *domain.ExecutionMode
		moved    bool
		cordoned bool
	}{
		{name: "cordoned mode, moved", moved: true, cordoned: true},
		{name: "cordoned mode, not moved"},
		{name: "ward mode, moved", mode: new(domain.ExecutionModeWard), moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newInputFilesFixture(t)
			f.recordProof(t, agentTestProof(t, domain.BackendCordonedHostProcess, &specification, domain.ConformancePassed))
			f.composeCordon()
			addRunnerHost(t, f.store, "studio")
			f.engine.admission.namedHosts = []domain.ExecutionHostID{"studio"}
			f.engine.admission.hostConfiguration = func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
				return agentTestDigest("5")
			}
			if tc.moved {
				moveProject(f.engine, tc.mode)
			} else {
				f.setProjectExecutionMode(tc.mode)
			}
			f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
			if !tc.cordoned {
				f.refuseRetiredWard(t, domain.RoleSpecifier)
				return
			}
			binding, stage := f.bindingAs(t, domain.RoleSpecifier)
			offers, _, admitted, err := f.engine.admitAttemptOffers(t.Context(), binding, stage, binding.invocation.ID)
			if err != nil || !admitted || len(offers.Admissions) != 1 || len(offers.Closed) != 0 {
				t.Fatalf("admit = %+v, %t, %v; want one offer", offers, admitted, err)
			}
			offer := offers.Admissions[0]
			want := struct {
				backend string
				host    domain.ExecutionHostID
				egress  domain.EgressProfile
			}{string(domain.BackendCordonedHostProcess), domain.DaemonHostID, domain.EgressHostOpen}
			if offer.Backend != want.backend || offer.Host() != want.host || offer.EgressProfile != want.egress {
				t.Fatalf("specifier offered on %s on %s with %s, want %+v", offer.Backend, offer.Host(), offer.EgressProfile, want)
			}
		})
	}
}

func TestCordonedSpecifierAdmissionReChecksTheSpecificationProof(t *testing.T) {
	t.Parallel()
	specification := domain.StageNameSpecification
	f := newInputFilesFixture(t)
	f.composeCordon()
	moveProject(f.engine, nil)
	f.bindConversation(t, 1, inputMessage(t, 1, domain.AuthorUser))
	_, admitted, err := f.admitAs(t, domain.RoleSpecifier)
	if admitted || !errors.Is(err, ErrAgentNotAdmissible) {
		t.Fatalf("cordoned specifier on the writer's proof alone = %t, %v; want a refusal", admitted, err)
	}
	if detail := admissionRefusalDetail(err); detail == nil || detail.Check != domain.AdmissionCheckAgentLaunchCoverage {
		t.Fatalf("refusal detail = %s, want %s", renderDetail(detail), domain.AdmissionCheckAgentLaunchCoverage)
	}
	if admission, admitted, err := f.admitAs(t, domain.RoleImplementer); err != nil || !admitted ||
		admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("cordoned writer without a specification proof = %s, %t, %v; want it admitted to the cordon",
			admission.Backend, admitted, err)
	}
	f.recordProof(t, agentTestProof(t, domain.BackendCordonedHostProcess, &specification, domain.ConformancePassed))
	admission, admitted, err := f.admitAs(t, domain.RoleSpecifier)
	if err != nil || !admitted || admission.Backend != string(domain.BackendCordonedHostProcess) {
		t.Fatalf("cordoned specifier after its proof passed = %s, %t, %v; want it admitted to the cordon",
			admission.Backend, admitted, err)
	}
}
