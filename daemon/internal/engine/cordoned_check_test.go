package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	execfake "github.com/freeside-ai/freeside/daemon/internal/exec/fake"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

// fakeCheckPort is a CordonedCheckPort that records what the engine asks of
// it. RecoverCheck returns ends[runID], ErrCordonEndUnproven for a run named
// in unproven, and ErrCordonNoRun otherwise.
type fakeCheckPort struct {
	mu       sync.Mutex
	end      CordonedCheckEnd
	ends     map[string]CordonedCheckEnd
	unproven map[string]bool
	// err is what RecoverCheck returns of every run, and checkErr what Check
	// does, starting nothing.
	err, checkErr error
	checks        []CordonedCheck
	recovered     []string
	released      []string
	// events is every call in order, as "check", "recover", or "release"
	// and the run's name.
	events []string
}

func (p *fakeCheckPort) Check(_ context.Context, check CordonedCheck) (CordonedCheckEnd, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checks = append(p.checks, check)
	p.events = append(p.events, "check "+check.RunID)
	if p.checkErr != nil {
		return CordonedCheckEnd{}, p.checkErr
	}
	return p.end, nil
}

func (p *fakeCheckPort) RecoverCheck(_ context.Context, runID string) (CordonedCheckEnd, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recovered = append(p.recovered, runID)
	p.events = append(p.events, "recover "+runID)
	if p.err != nil {
		return CordonedCheckEnd{}, p.err
	}
	if p.unproven[runID] {
		return CordonedCheckEnd{}, stage.ErrCordonEndUnproven
	}
	if end, ok := p.ends[runID]; ok {
		return end, nil
	}
	return CordonedCheckEnd{}, stage.ErrCordonNoRun
}

func (p *fakeCheckPort) ReleaseFinished(_ context.Context, runIDs []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.released = append(p.released, runIDs...)
	for _, runID := range runIDs {
		p.events = append(p.events, "release "+runID)
	}
}

func (p *fakeCheckPort) snapshot() (checks []CordonedCheck, recovered, released []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.checks), slices.Clone(p.recovered), slices.Clone(p.released)
}

// TestSelectVerificationRoute is the selection rule over a run's record:
// cordoned writers alone self-check an image project's candidate, a warded
// writer, a hand-back, or no writer keeps the slot executor, a project with
// no image self-checks every candidate, any uncordoned writer sends the
// candidate to uncordoned checks of the class that covers every one of them,
// whoever else wrote it, and a writer of any other class holds. A specifier
// or a reviewer is never a writer.
func TestSelectVerificationRoute(t *testing.T) {
	t.Parallel()
	runID := domain.RunID("run-1")
	writer := func(id domain.InvocationID, class domain.RunnerBackendClass) domain.ExecutionAdmission {
		return domain.ExecutionAdmission{InvocationID: id, Backend: string(class)}
	}
	implementer := func(class domain.RunnerBackendClass) domain.ExecutionAdmission {
		return writer(productionInvocationID(runID), class)
	}
	remediator := writer(remediationInvocationID(runID, 1), domain.BackendFreshVMReadOnlyVolumeHandoff)
	specifier := writer(specificationInvocationID(runID, 1), domain.BackendFreshVMReadOnlyVolumeHandoff)
	reviewer := writer("review-run-1", domain.BackendUncordonedDesktopHostProcess)
	handBack := []domain.PublicationSuccessor{{RunID: runID, Origin: domain.PublicationSuccessorHandBack}}
	cordoned := implementer(domain.BackendCordonedHostProcess)
	warded := implementer(domain.BackendFreshVMReadOnlyVolumeHandoff)
	simulator := implementer(domain.BackendUncordonedSimulatorHostProcess)
	desktop := writer(remediationInvocationID(runID, 1), domain.BackendUncordonedDesktopHostProcess)
	unnamed := writer(remediationInvocationID(runID, 2), domain.BackendCredentialFreeHostVerification)

	for _, tc := range []struct {
		name       string
		noImage    bool
		admissions []domain.ExecutionAdmission
		chain      []domain.PublicationSuccessor
		want       verificationRoute
		// class is the uncordoned class the route names; cordoned for a
		// self-check, and none for any other.
		class domain.RunnerBackendClass
	}{
		{name: "cordoned writer only", admissions: []domain.ExecutionAdmission{cordoned}, want: routeSelfCheck},
		{
			name:       "cordoned writer, warded specifier and reviewer",
			admissions: []domain.ExecutionAdmission{specifier, cordoned, reviewer}, want: routeSelfCheck,
		},
		{
			name:       "cordoned writer, warded remediator",
			admissions: []domain.ExecutionAdmission{cordoned, remediator}, want: routeSlotExecutor,
		},
		{
			name:       "cordoned writer, hand-back",
			admissions: []domain.ExecutionAdmission{cordoned}, chain: handBack, want: routeSlotExecutor,
		},
		{name: "no writer", admissions: []domain.ExecutionAdmission{specifier}, want: routeSlotExecutor},
		{name: "warded writer", admissions: []domain.ExecutionAdmission{warded}, want: routeSlotExecutor},
		{
			name: "no image, warded writer and hand-back", noImage: true,
			admissions: []domain.ExecutionAdmission{warded}, chain: handBack, want: routeSelfCheck,
		},
		{
			name: "uncordoned writer", admissions: []domain.ExecutionAdmission{specifier, simulator},
			want: routeUncordonedCheck, class: domain.BackendUncordonedSimulatorHostProcess,
		},
		{
			name: "cordoned and uncordoned writers", admissions: []domain.ExecutionAdmission{cordoned, desktop},
			want: routeUncordonedCheck, class: domain.BackendUncordonedDesktopHostProcess,
		},
		{
			name: "warded and uncordoned writers", admissions: []domain.ExecutionAdmission{warded, desktop},
			want: routeUncordonedCheck, class: domain.BackendUncordonedDesktopHostProcess,
		},
		{
			name: "uncordoned writer, hand-back", admissions: []domain.ExecutionAdmission{simulator}, chain: handBack,
			want: routeUncordonedCheck, class: domain.BackendUncordonedSimulatorHostProcess,
		},
		{
			name: "no image, uncordoned writer", noImage: true, admissions: []domain.ExecutionAdmission{simulator},
			want: routeUncordonedCheck, class: domain.BackendUncordonedSimulatorHostProcess,
		},
		{
			name: "two uncordoned classes", admissions: []domain.ExecutionAdmission{simulator, desktop},
			want: routeUncordonedCheck, class: domain.BackendUncordonedSimulatorDesktopHostProcess,
		},
		{
			name: "uncordoned writer and a class with no room", admissions: []domain.ExecutionAdmission{simulator, unnamed},
			want: routeHold,
		},
		{
			name: "no image, a class with no room", noImage: true, admissions: []domain.ExecutionAdmission{unnamed},
			want: routeHold,
		},
	} {
		if tc.want == routeSelfCheck {
			tc.class = domain.BackendCordonedHostProcess
		}
		if got, class := selectVerificationRoute(runID, tc.noImage, tc.admissions, tc.chain); got != tc.want || class != tc.class {
			t.Errorf("%s: route = %q as %q, want %q as %q", tc.name, got, class, tc.want, tc.class)
		}
	}
}

// selfCheckRecipe has one project_image command and one macos_host command,
// at ordinal 1.
var selfCheckRecipe = []byte(`{"commands":[["/usr/bin/true"],` +
	`{"argv":["/usr/bin/make","test"],"room":"macos_host"}],"capture":"none"}`)

// TestCordonedSelfCheckAdmitsRunsAndReleases drives a cordoned writer's
// candidate through the self-check: its macos_host command runs as a check
// launch under one admission that holds a place in the daemon host's
// cordoned count, the ward room keeps its placement, a full host holds the
// verification under cordoned_launch_cap until a place frees, no check port
// holds it under backend_not_conformant, and the place is given back only
// once every check's end is proven, by the pass or the end-of-task release.
func TestCordonedSelfCheckAdmitsRunsAndReleases(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newCordonedImplementer(t)
	f, engine := c.specificationFixture, c.engine
	if _, err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, started := c.driver.StartSpec(c.id); !started {
		t.Fatal("the cordoned writer did not start")
	}
	port := &fakeCheckPort{end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 3, Output: []byte("fail\n")}}
	ports := CordonedCheckPorts{domain.DaemonHostID: port}
	engine.cordonedChecks = ports
	running := NewRunningWork()
	w := &productionPublicationWorkflow{
		store: f.store, attention: f.signet, now: func() time.Time { return *f.now }, running: running,
		cordonedChecks: ports, admitCordonedCheck: engine.admitCordonedCheck,
		admitUncordonedCheck: engine.admitUncordonedCheck,
	}
	task := verificationTask(c.runID, c.id)
	invocation := task.verificationInvocationID()
	binding := productionBinding{admission: domain.ExecutionAdmission{
		Base: domain.BaseRevision{Repo: "acme/widgets", BaseRef: "main"},
	}}
	storedAdmission := func() (domain.CordonedCheckAdmission, bool) {
		t.Helper()
		var (
			admission domain.CordonedCheckAdmission
			present   bool
		)
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			admission, present, err = tx.CordonedCheckAdmission(ctx, invocation)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return admission, present
	}
	rooms := func() (verificationRoomSet, error) {
		return w.verificationRooms(ctx, task, binding, hostRoomForTest{}, selfCheckRecipe, nil, "candidate-sha")
	}

	set, err := rooms()
	if err != nil {
		t.Fatalf("verificationRooms = %v", err)
	}
	if placed, ok := set.rooms[verify.ClassProjectImage].(verify.PlacedRoom); !ok || placed.Placement() != wardPlacement {
		t.Fatalf("project_image room = %T, want the ward room placed at %+v", set.rooms[verify.ClassProjectImage], wardPlacement)
	}
	room, ok := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	if !ok {
		t.Fatalf("macos_host room = %T, want the cordoned check room", set.rooms[verify.ClassMacOSHost])
	}
	wantPlacement := verify.Placement{
		IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
	}
	if room.Placement() != wantPlacement {
		t.Fatalf("check room placement = %+v, want %+v", room.Placement(), wantPlacement)
	}
	admission, present := storedAdmission()
	if !present || admission.EndedAt != nil || admission.Commands != 2 ||
		admission.OperatingMode != domain.ModeUnattended ||
		admission.BackendConfigurationDigest != c.cordon.ConfigurationDigest() ||
		set.checks == nil || set.checks.InvocationID != invocation {
		t.Fatalf("admission = %+v (present %t), set.checks = %+v", admission, present, set.checks)
	}

	result, err := room.Run(ctx, "/work/step", []string{"/usr/bin/make", "test"})
	if err != nil || result.ExitCode != 3 || string(result.Output) != "fail\n" {
		t.Fatalf("Run = %+v, %v; want the check's exit 3", result, err)
	}
	runID := cordonedCheckRunID(invocation, 1)
	settled := []string{cordonedCheckRunID(invocation, 0), runID}
	checks, recovered, released := port.snapshot()
	wantCheck := CordonedCheck{
		Class: domain.BackendCordonedHostProcess, RunID: runID, Workspace: "/work/step", Repository: "acme/widgets", BaseRef: "main",
		BaseSHA: "candidate-sha", Argv: []string{"/usr/bin/make", "test"}, OperatingMode: domain.ModeUnattended,
	}
	if len(checks) != 1 || !checksEqual(checks[0], wantCheck) {
		t.Fatalf("checks = %+v, want %+v", checks, wantCheck)
	}
	if !slices.Equal(recovered, settled) || !slices.Equal(released, []string{runID}) {
		t.Fatalf("recovered %v and released %v, want %v settled first and %s released after", recovered, released, settled, runID)
	}
	if _, err := room.Run(ctx, "/work/step", []string{"/usr/bin/true"}); !errors.Is(err, verify.ErrInvalidOptions) {
		t.Fatalf("a second Run = %v, want the room's recipe bound", err)
	}

	// The check ran, and its end is not proven: the place stays held.
	port.mu.Lock()
	port.unproven = map[string]bool{runID: true}
	port.mu.Unlock()
	if err := w.releaseCordonedChecks(ctx, *set.checks); err != nil {
		t.Fatal(err)
	}
	if admission, _ := storedAdmission(); admission.EndedAt != nil {
		t.Fatal("a check whose end is not proven gave its place back")
	}
	port.mu.Lock()
	port.unproven = nil
	port.ends = map[string]CordonedCheckEnd{runID: {EndedBy: stage.CordonEndedByExited, ExitCode: 3}}
	port.mu.Unlock()
	if err := w.releaseCordonedChecks(ctx, *set.checks); err != nil {
		t.Fatal(err)
	}
	if admission, _ := storedAdmission(); admission.EndedAt == nil {
		t.Fatal("every check's end is proven and the place is still held")
	}
	if _, _, released := port.snapshot(); !slices.Equal(released, []string{runID, runID}) {
		t.Fatalf("released %v, want the proven run released again", released)
	}

	// The writer holds the host's one place: the verification waits.
	one := 1
	setOverride := func(override *int) {
		t.Helper()
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			_, err := tx.SetExecutionHostCordonedCountOverride(ctx, domain.DaemonHostID, override)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setOverride(&one)
	_, err = rooms()
	if !errors.Is(err, domain.ErrCordonedLaunchCap) || !productionPublicationRetryableFailure(err) {
		t.Fatalf("verificationRooms on a full host = %v, want a retryable cap refusal", err)
	}
	if err := w.recordRetryableHold(ctx, task, err); err != nil {
		t.Fatal(err)
	}
	hold := storedRunHold(t, f.store, c.runID)
	if hold == nil || hold.Reason != domain.HoldCordonedLaunchCap || hold.InvocationID == nil ||
		*hold.InvocationID != invocation || hold.CordonedLaunch == nil {
		t.Fatalf("hold = %+v, want cordoned_launch_cap under %s with its fact", hold, invocation)
	}
	if !launchWaiting(t, f.store, invocation) {
		t.Fatal("the refused verification is not in the cordoned launch order")
	}
	if admission, _ := storedAdmission(); admission.EndedAt == nil {
		t.Fatal("a refused admission reopened its place")
	}

	// A place frees: the grant clears the hold.
	setOverride(nil)
	if set, err = rooms(); err != nil {
		t.Fatalf("verificationRooms with a place free = %v", err)
	}
	if hold := storedRunHold(t, f.store, c.runID); hold != nil {
		t.Fatalf("hold after the grant = %+v", hold)
	}
	if launchWaiting(t, f.store, invocation) {
		t.Fatal("the granted verification still waits in the cordoned launch order")
	}
	if admission, _ := storedAdmission(); admission.EndedAt != nil {
		t.Fatal("the grant did not reopen the place")
	}

	// No check port: the verification holds, and never moves rooms.
	engine.cordonedChecks = nil
	_, err = rooms()
	if !errors.Is(err, errCordonedCheckUnavailable) || !productionPublicationRetryableFailure(err) {
		t.Fatalf("verificationRooms with no port = %v, want a retryable unavailable refusal", err)
	}
	if err := w.recordRetryableHold(ctx, task, err); err != nil {
		t.Fatal(err)
	}
	if hold := storedRunHold(t, f.store, c.runID); hold == nil || hold.Reason != domain.HoldBackendNotConformant ||
		hold.InvocationID == nil || *hold.InvocationID != invocation {
		t.Fatalf("hold = %+v, want backend_not_conformant under %s", hold, invocation)
	}

	// The end-of-task release frees an open place only once its run has no
	// pending task, and never while a pending task can't be read. The
	// earlier check's directory is gone, as its release removed it.
	port.mu.Lock()
	port.ends = nil
	port.mu.Unlock()
	released = func() []string { _, _, released := port.snapshot(); return released }()
	for _, pending := range []struct {
		runs  map[domain.RunID]bool
		known bool
	}{{runs: map[domain.RunID]bool{c.runID: true}, known: true}, {known: false}} {
		started, err := w.releaseEndedCordonedChecks(ctx, pending.runs, pending.known)
		if err != nil || len(started) != 0 {
			t.Fatalf("release with the run pending (known %t) started %d, %v", pending.known, len(started), err)
		}
	}
	started, err := w.releaseEndedCordonedChecks(ctx, map[domain.RunID]bool{}, true)
	if err != nil || len(started) != 1 {
		t.Fatalf("release of an ended run's place started %d, %v; want one", len(started), err)
	}
	<-started[0]
	if _, err := w.outcomes.collect(); err != nil {
		t.Fatal(err)
	}
	if admission, _ := storedAdmission(); admission.EndedAt == nil {
		t.Fatal("the end-of-task release kept an ended run's place")
	}
	if _, _, now := port.snapshot(); !slices.Equal(now, released) {
		t.Fatalf("the release of checks that never ran released %v", now[len(released):])
	}

	// A verification that stored its report with a check's end unproven:
	// its run's task is still pending, but no pass runs those checks
	// again, so the next pass's release frees the place once the end is
	// proven.
	engine.cordonedChecks = ports
	if _, err := rooms(); err != nil {
		t.Fatalf("verificationRooms to reopen the place = %v", err)
	}
	record := func(of domain.InvocationID) {
		t.Helper()
		if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
			return tx.RecordVerificationCommands(ctx, []domain.VerificationCommand{
				{InvocationID: of, RunID: c.runID, Ordinal: 0, Room: string(verify.ClassProjectImage)},
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Another verification of the same run storing its report leaves this
	// one's place for its own next pass.
	record(invocation + "/other")
	pending := map[domain.RunID]bool{c.runID: true}
	if started, err = w.releaseEndedCordonedChecks(ctx, pending, true); err != nil || len(started) != 0 {
		t.Fatalf("release after another verification's report started %d, %v; want none", len(started), err)
	}
	if admission, _ := storedAdmission(); admission.EndedAt != nil {
		t.Fatal("another verification's report ended this admission")
	}
	record(invocation)
	port.mu.Lock()
	port.unproven = map[string]bool{runID: true}
	port.mu.Unlock()
	if started, err = w.releaseEndedCordonedChecks(ctx, pending, true); err != nil || len(started) != 1 {
		t.Fatalf("release of a reported verification started %d, %v; want one", len(started), err)
	}
	<-started[0]
	if admission, _ := storedAdmission(); admission.EndedAt != nil {
		t.Fatal("a check whose end is not proven gave its place back")
	}
	port.mu.Lock()
	port.unproven = nil
	port.mu.Unlock()
	if started, err = w.releaseEndedCordonedChecks(ctx, pending, true); err != nil || len(started) != 1 {
		t.Fatalf("second release of a reported verification started %d, %v; want one", len(started), err)
	}
	<-started[0]
	if _, err := w.outcomes.collect(); err != nil {
		t.Fatal(err)
	}
	if admission, _ := storedAdmission(); admission.EndedAt == nil {
		t.Fatal("a reported verification's proven checks kept the place while its run is pending")
	}
}

func checksEqual(a, b CordonedCheck) bool {
	return a.Class == b.Class && a.RunID == b.RunID && a.Workspace == b.Workspace && a.Repository == b.Repository &&
		a.BaseRef == b.BaseRef && a.BaseSHA == b.BaseSHA && slices.Equal(a.Argv, b.Argv) &&
		a.OperatingMode == b.OperatingMode
}

// TestChecksAreReleasedByTheirOwnHost: a place is given back only on the word
// of its admission's host. The daemon's host would say no such run ever
// started, and is never asked; a host with no port, or one that doesn't
// answer, keeps the place, and so does a room built on it.
func TestChecksAreReleasedByTheirOwnHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newInputFilesFixture(t)
	addRunnerHost(t, f.store, "studio")
	class := domain.BackendUncordonedSimulatorHostProcess
	admission := domain.CordonedCheckAdmission{
		InvocationID: "verify-studio", RunID: f.run.ID, IsolationClass: class, ExecutionHostID: "studio",
		BackendConfigurationDigest: domain.Digest("sha256:" + strings.Repeat("c", 64)),
		OperatingMode:              domain.ModeAttendedDev, Commands: 1, AdmittedAt: agentTestAt,
	}
	if err := f.store.Write(ctx, func(tx *store.WriteTx) error {
		_, err := tx.AdmitCordonedCheck(ctx, admission, domain.UncordonedCapabilities(class))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	daemon, studio := &fakeCheckPort{}, &fakeCheckPort{}
	w := &productionPublicationWorkflow{store: f.store, now: func() time.Time { return agentTestAt }}
	release := func() bool {
		t.Helper()
		if err := w.releaseCordonedChecks(ctx, admission); err != nil {
			t.Fatal(err)
		}
		var stored domain.CordonedCheckAdmission
		if err := f.store.Read(ctx, func(tx *store.ReadTx) error {
			var err error
			stored, _, err = tx.CordonedCheckAdmission(ctx, admission.InvocationID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return stored.EndedAt != nil
	}
	w.cordonedChecks = CordonedCheckPorts{domain.DaemonHostID: daemon}
	if release() {
		t.Fatal("a host with no port gave the place back")
	}
	recipe := verify.Recipe{Commands: []verify.Command{{Argv: []string{"make"}, Class: verify.ClassMacOSHost}}}
	if _, err := newCordonedCheckRoom(w.cordonedChecks, admission, productionBinding{}, "sha", recipe, nil, verify.ClassMacOSHost); !errors.Is(err, errNoCheckPort) {
		t.Fatalf("a room on a host with no port = %v, want errNoCheckPort", err)
	}
	w.cordonedChecks["studio"] = studio
	studio.err = errors.New("the forward is down")
	if release() {
		t.Fatal("a host that doesn't answer gave the place back")
	}
	studio.err = nil
	studio.ends = map[string]CordonedCheckEnd{cordonedCheckRunID(admission.InvocationID, 0): {EndedBy: stage.CordonEndedByExited}}
	if !release() {
		t.Fatal("a proven end on the admission's host kept the place")
	}
	if len(daemon.events) != 0 {
		t.Fatalf("the daemon's host was asked: %v", daemon.events)
	}
	if want := []string{cordonedCheckRunID(admission.InvocationID, 0)}; !slices.Equal(studio.released, want) {
		t.Fatalf("released %v on the admission's host, want %v", studio.released, want)
	}
}

// cordonedCandidate is a candidate a cordoned run wrote on a named host, the
// first of hosts in id order, under attended_dev. The daemon has no cordon of
// its own, and each named host has a check port.
type cordonedCandidate struct {
	checkCandidate
	ports map[domain.ExecutionHostID]*fakeCheckPort
}

func newCordonedCandidate(t *testing.T, hosts ...domain.ExecutionHostID) cordonedCandidate {
	t.Helper()
	f := newInputFilesFixture(t)
	f.setProjectWriterClass(nil)
	if err := WithNamedHosts(hosts)(f.engine); err != nil {
		t.Fatal(err)
	}
	c := cordonedCandidate{ports: make(map[domain.ExecutionHostID]*fakeCheckPort)}
	ports := make(CordonedCheckPorts)
	for _, host := range hosts {
		addRunnerHost(t, f.store, host)
		c.ports[host] = exitedPort()
		ports[host] = c.ports[host]
	}
	writer, admitted, err := f.admitAs(t, domain.RoleImplementer)
	if err != nil || !admitted || writer.ExecutionHostID != slices.Min(hosts) {
		t.Fatalf("writer admitted %t on %q, %v; want %s", admitted, writer.ExecutionHostID, err, slices.Min(hosts))
	}
	c.checkCandidate = newCheckCandidate(f.recordFirstWriter(t, writer), writer, ports)
	return c
}

// setCondition records that condition holds on host.
func (c cordonedCandidate) setCondition(
	t *testing.T, host domain.ExecutionHostID, condition domain.ExecutionHostCondition,
) {
	t.Helper()
	if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
		_, err := tx.SetExecutionHostCondition(t.Context(), host, condition, agentTestAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// otherTask is a second task's verification.
func (c cordonedCandidate) otherTask(t *testing.T) productionPublicationTask {
	t.Helper()
	run := seedRunPolicy(t, c.store, domain.Run{
		ID: "run-other", ProjectID: c.run.ProjectID, SpecDigest: agentTestDigest("9"),
	}, nil)
	return verificationTask(run.ID, productionInvocationID(run.ID))
}

// TestCordonedCandidateIsCheckedOnANamedHost: a daemon with a named host and
// no cordon of its own runs a cordoned candidate's macos_host command as a
// cordoned check there, and the room's placement, which the verdict records,
// names the class and that host. An attended offer binds no configuration. A
// probe the host refuses before the check starts is retryable, and another
// task's check on the host still runs.
func TestCordonedCandidateIsCheckedOnANamedHost(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "studio")
	set, err := c.rooms(t)
	if err != nil {
		t.Fatal(err)
	}
	want := verify.Placement{IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: "studio"}
	room, ok := set.rooms[verify.ClassMacOSHost].(*cordonedCheckRoom)
	if !ok || room.Placement() != want {
		t.Fatalf("macos_host room = %+v, want a check room at %+v", set.rooms[verify.ClassMacOSHost], want)
	}
	if placed, ok := set.rooms[verify.ClassProjectImage].(verify.PlacedRoom); !ok || placed.Placement() != wardPlacement {
		t.Fatalf("project_image room = %T, want the ward's", set.rooms[verify.ClassProjectImage])
	}
	if held := c.held(t); held == nil || held.ExecutionHostID != "studio" ||
		held.BackendConfigurationDigest != domain.UnboundBackendConfigurationDigest {
		t.Fatalf("held = %+v, want studio with no configuration bound", held)
	}

	port := c.ports["studio"]
	port.checkErr = errors.Join(ErrCordonNotConformant, store.ErrBackendNotConformant)
	if _, err := room.Run(t.Context(), "/work/step", []string{"/usr/bin/make", "test"}); err == nil ||
		!productionPublicationRetryableFailure(productionPublicationRetryableError(err)) {
		t.Fatalf("a check the host refused to start = %v, want a retryable refusal", err)
	}
	port.checkErr = nil
	other, err := c.engine.admitCordonedCheck(t.Context(), c.otherTask(t), 1)
	if err != nil {
		t.Fatalf("another task's check after the refusal = %v", err)
	}
	otherRoom := &cordonedCheckRoom{port: port, admission: other, ordinals: []int{0}}
	if _, err := otherRoom.Run(t.Context(), "/work/step", []string{"/usr/bin/true"}); err != nil {
		t.Fatalf("another task's check on the host = %v", err)
	}
}

// TestCordonedCheckTakesTheWorktreeHostThenTheLeastLoaded: the store's rule
// places a check among the named hosts the gate offers.
func TestCordonedCheckTakesTheWorktreeHostThenTheLeastLoaded(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "attic", "loft", "studio")
	admit := func(task productionPublicationTask, want domain.ExecutionHostID) {
		t.Helper()
		admission, err := c.engine.admitCordonedCheck(t.Context(), task, 1)
		if err != nil || admission.ExecutionHostID != want {
			t.Fatalf("admitted on %q, %v; want %s", admission.ExecutionHostID, err, want)
		}
	}
	// attic holds the candidate's worktree and its writer's place. The other
	// task has no worktree, and loft is the first host with no launch.
	admit(c.task, "attic")
	admit(c.otherTask(t), "loft")
}

// TestUnattendedCheckIsOfferedOnEachProvenNamedHost: under unattended
// operation a named host is offered only on a current passed proof of the
// configuration its launcher last named that declares the class's floor. A
// host without one is closed alone, and one with one takes the check.
func TestUnattendedCheckIsOfferedOnEachProvenNamedHost(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	named, moved := agentTestDigest("5"), agentTestDigest("6")
	floor := domain.CordonedCapabilities()
	prove := func(digest domain.Digest, capabilities domain.CapabilitySnapshot) func(*testing.T, *store.Store) {
		return func(t *testing.T, st *store.Store) { proveHost(t, st, "attic", class, digest, capabilities) }
	}
	for name, seed := range map[string]func(*testing.T, *store.Store){
		"no proof":              func(*testing.T, *store.Store) {},
		"below the floor":       prove(named, domain.NewCapabilitySnapshot(floor[1:]...)),
		"another configuration": prove(moved, floor),
		"failed": func(t *testing.T, st *store.Store) {
			proveHost(t, st, "attic", class, named, floor)
			failHostProof(t, st, "attic", class, named)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The worktree's host is the one that isn't proven, so only its
			// closing sends the check to studio.
			c := newCordonedCandidate(t, "attic", "studio")
			c.engine.admission.environment.OperatingMode = domain.ModeUnattended
			c.engine.admission.hostConfiguration = func(
				_ domain.ExecutionHostID, got domain.RunnerBackendClass,
			) domain.Digest {
				if got != class {
					return ""
				}
				return named
			}
			seed(t, c.store)
			unproven := closedHost("attic", domain.ExecutionHostProofNotCurrent)
			_, err := c.rooms(t)
			hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
			want := &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
				unproven,
				closedHost(domain.DaemonHostID, domain.ExecutionHostUnreachable),
				closedHost("studio", domain.ExecutionHostProofNotCurrent),
			}}
			if !reflect.DeepEqual(hold.CordonedLaunch, want) {
				t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, want)
			}

			proveHost(t, c.store, "studio", class, named, floor)
			if _, err := c.rooms(t); err != nil {
				t.Fatal(err)
			}
			held := c.held(t)
			if held == nil || held.ExecutionHostID != "studio" || held.BackendConfigurationDigest != named {
				t.Fatalf("held = %+v, want studio on %s", held, named)
			}
			if hold := storedRunHold(t, c.store, c.run.ID); hold != nil {
				t.Fatalf("hold after the grant = %+v", hold)
			}
		})
	}
}

// TestCordonedCheckWaitsForANamedHost: on a daemon that composes named hosts,
// a verification no host can take holds under the cordoned launch cap's
// reason, naming every recorded host and what closes it, joins no launch
// order, and admits nothing, whatever closed each host. A host that is only
// full, or under memory pressure, leaves it in the order as before.
func TestCordonedCheckWaitsForANamedHost(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	floor := domain.CordonedCapabilities()
	backend := execfake.RunnerBackend{BackendName: string(class), Caps: exec.NewCapabilitySet(floor...)}
	unreachable := []domain.ExecutionHostCondition{domain.ExecutionHostUnreachable}
	unproven := []domain.ExecutionHostCondition{domain.ExecutionHostProofNotCurrent}
	for _, tc := range []struct {
		name   string
		mode   domain.OperatingMode
		cordon exec.ConfigurationBoundBackend
		// ported gives the daemon's host a check port.
		ported bool
		// daemonRecorded are conditions the daemon host's record carries.
		daemonRecorded []domain.ExecutionHostCondition
		daemon, studio []domain.ExecutionHostCondition
	}{
		{name: "no daemon cordon", daemon: unreachable, studio: unreachable},
		{
			name: "daemon cordon below the floor", mode: domain.ModeUnattended, ported: true,
			cordon: execfake.RunnerBackend{BackendName: string(class)},
			daemon: unproven, studio: unproven,
		},
		{name: "daemon cordon with no port", cordon: backend, daemon: unreachable, studio: unreachable},
		{
			name: "daemon host closed on its record", cordon: backend, ported: true,
			daemonRecorded: []domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession},
			daemon:         []domain.ExecutionHostCondition{domain.ExecutionHostNoDesktopSession}, studio: unreachable,
		},
		{
			name: "daemon host's durable proof missing", mode: domain.ModeUnattended, cordon: backend, ported: true,
			daemon: unproven, studio: unproven,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCandidate(t, "studio")
			addRunnerHost(t, c.store, "attic", domain.ExecutionHostOtherBuild)
			if tc.mode != "" {
				c.engine.admission.environment.OperatingMode = tc.mode
			} else {
				delete(c.engine.cordonedChecks, "studio")
			}
			if tc.cordon != nil {
				c.engine.admission.cordons = daemonCordon(tc.cordon)
			}
			if tc.ported {
				c.engine.cordonedChecks[domain.DaemonHostID] = exitedPort()
			}
			for _, condition := range tc.daemonRecorded {
				c.setCondition(t, domain.DaemonHostID, condition)
			}
			_, err := c.rooms(t)
			hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
			want := &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
				closedHost("attic", domain.ExecutionHostOtherBuild),
				closedHost(domain.DaemonHostID, tc.daemon...),
				closedHost("studio", tc.studio...),
			}}
			if !reflect.DeepEqual(hold.CordonedLaunch, want) {
				t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, want)
			}
			if launchWaiting(t, c.store, c.task.verificationInvocationID()) {
				t.Fatal("a check no host can take joined the cordoned launch order")
			}
			if held := c.held(t); held != nil {
				t.Fatalf("the refused verification holds %+v", held)
			}
		})
	}

	// Memory pressure closes no host for good: the store's refusal waits in
	// the order.
	c := newCordonedCandidate(t, "studio")
	c.setCondition(t, "studio", domain.ExecutionHostMemoryPressure)
	_, err := c.rooms(t)
	c.requireHold(t, err, domain.HoldCordonedLaunchCap)
	if !launchWaiting(t, c.store, c.task.verificationInvocationID()) {
		t.Fatal("a check waiting for memory is not in the cordoned launch order")
	}
}

// TestDaemonCordonBelowTheFloorLeavesNamedHostsOpen: the daemon host's own
// cordon refuses nothing on a named host.
func TestDaemonCordonBelowTheFloorLeavesNamedHostsOpen(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	c := newCordonedCandidate(t, "studio")
	c.engine.admission.environment.OperatingMode = domain.ModeUnattended
	c.engine.admission.cordons = daemonCordon(execfake.RunnerBackend{BackendName: string(class)})
	c.engine.cordonedChecks[domain.DaemonHostID] = exitedPort()
	c.engine.admission.hostConfiguration = func(domain.ExecutionHostID, domain.RunnerBackendClass) domain.Digest {
		return agentTestDigest("5")
	}
	proveHost(t, c.store, "studio", class, agentTestDigest("5"), domain.CordonedCapabilities())
	// While the named host waits for memory, the store's hold still says what
	// closes the daemon's.
	setPressure := func(on bool) {
		t.Helper()
		if err := c.store.Write(t.Context(), func(tx *store.WriteTx) error {
			var err error
			if on {
				_, err = tx.SetExecutionHostCondition(
					t.Context(), "studio", domain.ExecutionHostMemoryPressure, agentTestAt)
			} else {
				_, err = tx.ClearExecutionHostCondition(
					t.Context(), "studio", domain.ExecutionHostMemoryPressure)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setPressure(true)
	_, err := c.rooms(t)
	hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
	want := &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{
		closedHost(domain.DaemonHostID, domain.ExecutionHostProofNotCurrent),
		closedHost("studio", domain.ExecutionHostMemoryPressure),
	}}
	if !reflect.DeepEqual(hold.CordonedLaunch, want) {
		t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, want)
	}
	setPressure(false)
	if _, err := c.rooms(t); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held == nil || held.ExecutionHostID != "studio" {
		t.Fatalf("held = %+v, want studio", held)
	}
}

// TestAnUnprovenNamedHostLeavesTheDaemonsOpen: under unattended operation the
// daemon's host takes the check on its own durable proof, with its cordon's
// configuration bound, whatever closes the named hosts.
func TestAnUnprovenNamedHostLeavesTheDaemonsOpen(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	c := newCordonedCandidate(t, "studio")
	c.engine.admission.environment.OperatingMode = domain.ModeUnattended
	cordon := execfake.RunnerBackend{
		BackendName: string(class), Caps: exec.NewCapabilitySet(domain.CordonedCapabilities()...),
	}
	c.engine.admission.cordons = daemonCordon(cordon)
	c.engine.cordonedChecks[domain.DaemonHostID] = exitedPort()
	proveHost(t, c.store, domain.DaemonHostID, class, cordon.ConfigurationDigest(), domain.CordonedCapabilities())
	if _, err := c.rooms(t); err != nil {
		t.Fatal(err)
	}
	if held := c.held(t); held == nil || held.ExecutionHostID != domain.DaemonHostID ||
		held.BackendConfigurationDigest != cordon.ConfigurationDigest() {
		t.Fatalf("held = %+v, want the daemon's host on its cordon's configuration", held)
	}
}

// TestAHeldCordonedPlaceWaitsForItsHost: once a verification holds a place on
// a named host, it waits for that host while it is closed, unproven since the
// daemon went unattended, or not composed here, and never moves to an open one. Its place stays
// held, and the open host is never asked about its checks.
func TestAHeldCordonedPlaceWaitsForItsHost(t *testing.T) {
	t.Parallel()
	for name, close := range map[string]func(*testing.T, cordonedCandidate) domain.ExecutionHostCondition{
		"closed on its record": func(t *testing.T, c cordonedCandidate) domain.ExecutionHostCondition {
			c.setCondition(t, "attic", domain.ExecutionHostUnreachable)
			return domain.ExecutionHostUnreachable
		},
		"no port": func(_ *testing.T, c cordonedCandidate) domain.ExecutionHostCondition {
			delete(c.engine.cordonedChecks, "attic")
			return domain.ExecutionHostUnreachable
		},
		"not composed": func(_ *testing.T, c cordonedCandidate) domain.ExecutionHostCondition {
			c.engine.admission.namedHosts = []domain.ExecutionHostID{"studio"}
			return domain.ExecutionHostUnreachable
		},
		"unattended without a proof": func(t *testing.T, c cordonedCandidate) domain.ExecutionHostCondition {
			named := agentTestDigest("5")
			c.engine.admission.environment.OperatingMode = domain.ModeUnattended
			c.engine.admission.hostConfiguration = func(
				domain.ExecutionHostID, domain.RunnerBackendClass,
			) domain.Digest {
				return named
			}
			proveHost(t, c.store, "studio", domain.BackendCordonedHostProcess, named, domain.CordonedCapabilities())
			return domain.ExecutionHostProofNotCurrent
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCandidate(t, "attic", "studio")
			if _, err := c.rooms(t); err != nil {
				t.Fatal(err)
			}
			before := c.held(t)
			if before == nil || before.ExecutionHostID != "attic" {
				t.Fatalf("held = %+v, want attic", before)
			}
			closed := close(t, c)
			_, err := c.rooms(t)
			hold := c.requireHold(t, err, domain.HoldCordonedLaunchCap)
			want := &domain.CordonedLaunchHold{Hosts: []domain.CordonedLaunchHost{closedHost("attic", closed)}}
			if !reflect.DeepEqual(hold.CordonedLaunch, want) {
				t.Fatalf("hold fact = %+v, want %+v", hold.CordonedLaunch, want)
			}
			if after := c.held(t); !reflect.DeepEqual(after, before) {
				t.Fatalf("held = %+v, want %+v unchanged", after, before)
			}
			if asked := c.ports["studio"].events; len(asked) != 0 {
				t.Fatalf("another host was asked: %v", asked)
			}
		})
	}
}

// failHostProof records on host a failed conformance pass of class for
// digest, newer than the ones recorded before it.
func failHostProof(
	t *testing.T, st *store.Store, host domain.ExecutionHostID, class domain.RunnerBackendClass, digest domain.Digest,
) {
	t.Helper()
	failed, err := domain.NewBackendConformance(domain.BackendConformanceInput{
		Backend: class, Outcome: domain.ConformanceFailed, ConfigurationDigest: digest, ProvedAt: unattendedExportEpoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(t.Context(), func(tx *store.InternalTx) error {
		_, err := tx.RecordBackendConformance(t.Context(), host, failed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAPlaceWhoseProofIsLostIsReleasedOnAProvenEnd: an unattended place whose
// admitted configuration failed its newest proof, on a host proven on another
// configuration since, ends once its own host proves how every check ended,
// and the pass after admits the verification afresh there. Until then it is
// kept, and no check runs.
func TestAPlaceWhoseProofIsLostIsReleasedOnAProvenEnd(t *testing.T) {
	t.Parallel()
	const class = domain.BackendCordonedHostProcess
	admitted, moved := agentTestDigest("5"), agentTestDigest("6")
	floor := domain.CordonedCapabilities()
	exited := CordonedCheckEnd{EndedBy: stage.CordonEndedByExited}
	for name, tc := range map[string]struct {
		seed func(port *fakeCheckPort, runIDs []string)
		free bool
	}{
		"every check ended": {func(port *fakeCheckPort, runIDs []string) {
			port.ends = map[string]CordonedCheckEnd{}
			for _, runID := range runIDs {
				port.ends[runID] = exited
			}
		}, true},
		"one ended, the rest never started": {func(port *fakeCheckPort, runIDs []string) {
			port.ends = map[string]CordonedCheckEnd{runIDs[0]: exited}
		}, true},
		"an end is not proven": {func(port *fakeCheckPort, runIDs []string) {
			port.ends = map[string]CordonedCheckEnd{runIDs[0]: exited}
			port.unproven = map[string]bool{runIDs[len(runIDs)-1]: true}
		}, false},
		"the host does not answer": {func(port *fakeCheckPort, _ []string) {
			port.err = errors.New("the forward is down")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCordonedCandidate(t, "attic", "studio")
			configuration := admitted
			c.engine.admission.environment.OperatingMode = domain.ModeUnattended
			c.engine.admission.hostConfiguration = func(
				_ domain.ExecutionHostID, got domain.RunnerBackendClass,
			) domain.Digest {
				if got != class {
					return ""
				}
				return configuration
			}
			proveHost(t, c.store, "attic", class, admitted, floor)
			if _, err := c.rooms(t); err != nil {
				t.Fatal(err)
			}
			before := c.held(t)
			if before == nil || before.ExecutionHostID != "attic" || before.BackendConfigurationDigest != admitted {
				t.Fatalf("held = %+v, want attic on %s", before, admitted)
			}
			runIDs := CordonedCheckRunIDs(before.InvocationID, before.Commands)
			if len(runIDs) < 2 {
				t.Fatalf("the place covers %d checks, want several", len(runIDs))
			}

			failHostProof(t, c.store, "attic", class, admitted)
			configuration = moved
			proveHost(t, c.store, "attic", class, moved, floor)
			proveHost(t, c.store, "studio", class, moved, floor)
			attic := c.ports["attic"]
			tc.seed(attic, runIDs)
			_, err := c.rooms(t)
			c.requireHold(t, err, domain.HoldBackendNotConformant)
			checks, _, released := attic.snapshot()
			if after := c.held(t); tc.free {
				if after != nil {
					t.Fatalf("held = %+v, want the place released", after)
				}
				var ended []string
				for _, runID := range runIDs {
					if _, ok := attic.ends[runID]; ok {
						ended = append(ended, runID)
					}
				}
				if !slices.Equal(released, ended) {
					t.Fatalf("released %v, want the ended runs %v", released, ended)
				}
			} else if !reflect.DeepEqual(after, before) || len(released) != 0 {
				t.Fatalf("held = %+v, released %v; want %+v unchanged and no run released", after, released, before)
			}
			if asked := c.ports["studio"].events; len(checks) != 0 || len(asked) != 0 {
				t.Fatalf("checks ran %v, another host was asked %v", checks, asked)
			}
			if !tc.free {
				return
			}

			if _, err := c.rooms(t); err != nil {
				t.Fatalf("the pass after the release = %v", err)
			}
			held := c.held(t)
			if held == nil || held.ExecutionHostID != "attic" || held.BackendConfigurationDigest != moved {
				t.Fatalf("held = %+v, want a new place on attic under %s", held, moved)
			}
			if hold := storedRunHold(t, c.store, c.run.ID); hold != nil {
				t.Fatalf("hold after the grant = %+v", hold)
			}
		})
	}
}

// TestAPlaceHeldSinceAttendedIsNeverReleasedForItsProof: on a daemon that
// composes no named host, a place admitted under attended_dev is refused
// while the daemon runs unattended with no passed proof. The place never had
// a proof to lose, so it is kept and its host isn't asked.
func TestAPlaceHeldSinceAttendedIsNeverReleasedForItsProof(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "attic")
	c.engine.admission.namedHosts = nil
	c.engine.admission.cordons = daemonCordon(execfake.RunnerBackend{
		BackendName: string(domain.BackendCordonedHostProcess), Caps: exec.NewCapabilitySet(domain.CordonedCapabilities()...),
	})
	port := exitedPort()
	c.engine.cordonedChecks[domain.DaemonHostID] = port
	if _, err := c.rooms(t); err != nil {
		t.Fatal(err)
	}
	before := c.held(t)
	if before == nil || before.ExecutionHostID != domain.DaemonHostID || before.OperatingMode != domain.ModeAttendedDev {
		t.Fatalf("held = %+v, want an attended place on the daemon's host", before)
	}
	c.engine.admission.environment.OperatingMode = domain.ModeUnattended
	_, err := c.rooms(t)
	c.requireHold(t, err, domain.HoldBackendNotConformant)
	if after := c.held(t); !reflect.DeepEqual(after, before) || len(port.events) != 0 {
		t.Fatalf("held = %+v, the host was asked %v; want %+v unchanged and nothing asked", after, port.events, before)
	}
}

// TestARemovedHostHoldsTheCheck: an offered host with no record by the write
// that places the check is a retryable hold and admits nothing, where a run
// with no record is still a contradiction.
func TestARemovedHostHoldsTheCheck(t *testing.T) {
	t.Parallel()
	c := newCordonedCandidate(t, "studio")
	offers := func(run domain.RunID, hosts ...domain.ExecutionHostID) store.CordonedCheckOffers {
		var offers store.CordonedCheckOffers
		for _, host := range hosts {
			offers.Offers = append(offers.Offers, store.CordonedCheckOffer{Admission: domain.CordonedCheckAdmission{
				InvocationID: c.task.verificationInvocationID(), RunID: run,
				IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: host,
				BackendConfigurationDigest: domain.UnboundBackendConfigurationDigest,
				OperatingMode:              domain.ModeAttendedDev, Commands: 1, AdmittedAt: agentTestAt,
			}})
		}
		return offers
	}
	_, err := c.engine.admitCheckOffers(t.Context(), c.task, offers(c.run.ID, "removed", "studio"))
	if !errors.Is(err, errCordonedCheckUnavailable) {
		t.Fatalf("an offered host with no record = %v, want errCordonedCheckUnavailable", err)
	}
	c.requireHold(t, verificationGateError(t.Context(), err), domain.HoldBackendNotConformant)
	if held := c.held(t); held != nil {
		t.Fatalf("the refused verification holds %+v", held)
	}
	unknown := c.task
	unknown.RunID = "run-unknown"
	if _, err := c.engine.admitCheckOffers(t.Context(), unknown, offers("run-unknown", "studio")); !errors.Is(err, store.ErrNotFound) ||
		productionPublicationRetryableFailure(verificationGateError(t.Context(), err)) {
		t.Fatalf("a run with no record = %v, want it loud", err)
	}
}

// TestCordonedCheckRoomEnds: a check's exit is the step's result, a stall
// or the step's own timeout fails the step with a line naming why, and a
// lost run or a cancellation that isn't the timeout is the room's error.
// Every run an earlier pass left, a later command's included, is settled
// before the first new check, and its result is never the step's.
func TestCordonedCheckRoomEnds(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	for _, tc := range []struct {
		name     string
		ctx      context.Context
		end      CordonedCheckEnd
		wantExit int
		wantLine string
		wantErr  bool
	}{
		{name: "exit", ctx: context.Background(), end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 0}},
		{
			name: "stall", ctx: context.Background(), end: CordonedCheckEnd{EndedBy: stage.CordonEndedByStalled, ExitCode: 0},
			wantExit: -1, wantLine: "stalled",
		},
		{
			name: "timeout", ctx: expired, end: CordonedCheckEnd{EndedBy: stage.CordonEndedByCanceled, ExitCode: 0},
			wantExit: -1, wantLine: "command timeout",
		},
		{name: "cancel", ctx: canceled, end: CordonedCheckEnd{EndedBy: stage.CordonEndedByCanceled}, wantErr: true},
		{
			name: "lost", ctx: context.Background(), end: CordonedCheckEnd{EndedBy: stage.CordonEndedByLost, ExitCode: -1, Reason: "gone"},
			wantErr: true,
		},
	} {
		got, err := checkStepResult(tc.ctx, "check-1", tc.end)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: result %+v, want the room's error", tc.name, got)
			}
			continue
		}
		if err != nil || got.ExitCode != tc.wantExit || !bytes.Contains(got.Output, []byte(tc.wantLine)) {
			t.Errorf("%s: result %+v, %v; want exit %d naming %q", tc.name, got, err, tc.wantExit, tc.wantLine)
		}
	}

	invocation := domain.InvocationID("verification-1")
	first, later := cordonedCheckRunID(invocation, 0), cordonedCheckRunID(invocation, 1)
	port := &fakeCheckPort{
		end: CordonedCheckEnd{EndedBy: stage.CordonEndedByExited, ExitCode: 1},
		ends: map[string]CordonedCheckEnd{
			first: {EndedBy: stage.CordonEndedByExited, ExitCode: 0},
			later: {EndedBy: stage.CordonEndedByExited, ExitCode: 0},
		},
	}
	recipe, err := verify.ParseRecipe([]byte(`{"commands":[{"argv":["/usr/bin/true"],"room":"macos_host"},` +
		`{"argv":["/usr/bin/false"],"room":"macos_host"}],"capture":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	room, err := newCordonedCheckRoom(CordonedCheckPorts{domain.DaemonHostID: port},
		domain.CordonedCheckAdmission{InvocationID: invocation, ExecutionHostID: domain.DaemonHostID, Commands: 2},
		productionBinding{}, "sha", recipe, nil, verify.ClassMacOSHost)
	if err != nil {
		t.Fatal(err)
	}
	got, err := room.Run(context.Background(), "/work", []string{"/usr/bin/true"})
	if err != nil || got.ExitCode != 1 {
		t.Fatalf("Run = %+v, %v; want the new check's exit 1, not the left run's 0", got, err)
	}
	port.mu.Lock()
	events := slices.Clone(port.events)
	port.mu.Unlock()
	want := []string{
		"recover " + first, "release " + first, "recover " + later, "release " + later,
		"check " + first, "release " + first,
	}
	if !slices.Equal(events, want) {
		t.Fatalf("calls = %v, want both left runs settled before the first check", events)
	}
}

// TestVerificationCommandsFromReport: each step of the verifier's report
// becomes one row, with its placement when the room recorded one and none
// otherwise; a verification with no report records no rows.
func TestVerificationCommandsFromReport(t *testing.T) {
	t.Parallel()
	report := verify.Report{
		HeadSHA: "head", RecipePath: ".freeside/verify.json", RecipeDigest: "sha256:recipe",
		Outcome: verify.OutcomeFailed, Findings: []verify.Finding{},
		Steps: []verify.Step{
			{
				Argv: []string{"/usr/bin/true"}, Room: verify.ClassProjectImage,
				IsolationClass: domain.BackendFreshVMReadOnlyVolumeHandoff, ExecutionHostID: domain.DaemonHostID,
			},
			{
				Argv: []string{"/usr/bin/make"}, Room: verify.ClassMacOSHost, ExitCode: 2,
				IsolationClass: domain.BackendCordonedHostProcess, ExecutionHostID: domain.DaemonHostID,
			},
			{Argv: []string{"/usr/bin/false"}, Room: verify.ClassMacOSHost},
		},
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	evidence := []verify.Evidence{
		{Artifact: domain.Artifact{Type: verify.ArtifactTypeCommandTranscript}},
		{Artifact: domain.Artifact{Type: verify.ArtifactTypeVerificationReport}, Content: append(raw, '\n')},
	}
	got, err := verificationCommands("verification-1", "run-1", evidence)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("rows = %+v, want three", got)
	}
	for ordinal, want := range []struct {
		room  verify.ExecutionClass
		class domain.RunnerBackendClass
	}{
		{verify.ClassProjectImage, domain.BackendFreshVMReadOnlyVolumeHandoff},
		{verify.ClassMacOSHost, domain.BackendCordonedHostProcess},
		{verify.ClassMacOSHost, ""},
	} {
		row := got[ordinal]
		if err := row.Validate(); err != nil {
			t.Errorf("row %d: %v", ordinal, err)
		}
		placed := row.IsolationClass != nil && *row.IsolationClass == want.class && *row.ExecutionHostID == domain.DaemonHostID
		if row.Ordinal != ordinal || row.Room != string(want.room) ||
			(want.class == "" && row.IsolationClass != nil) || (want.class != "" && !placed) {
			t.Errorf("row %d = %+v, want room %s placed %q", ordinal, row, want.room, want.class)
		}
	}
	if rows, err := verificationCommands("verification-1", "run-1", evidence[:1]); err != nil || rows != nil {
		t.Fatalf("no report gave %+v, %v; want no rows", rows, err)
	}
}
