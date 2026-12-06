package ward

import (
	"context"
	"errors"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

func suiteClaimsFixture(t *testing.T) (*Backend, SuiteFixture) {
	t.Helper()
	handoff := newHandoffFixture(t)
	seed := suiteSeed(t, handoff)
	return handoff.backend(t), SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	}
}

func TestNewSuiteDefaultsTheCredentialTargetAndVolumeSizes(t *testing.T) {
	t.Parallel()
	b, fx := suiteClaimsFixture(t)
	s, err := NewSuite(b, fx)
	if err != nil {
		t.Fatalf("NewSuite = %v", err)
	}
	if s.fx.CredentialTarget != "/credentials" {
		t.Errorf("default CredentialTarget = %q, want /credentials", s.fx.CredentialTarget)
	}
	if s.fx.WorkspaceSizeMB != 64 || s.fx.CredentialSizeMB != 8 {
		t.Errorf("default sizes = %d/%d MB, want 64/8", s.fx.WorkspaceSizeMB, s.fx.CredentialSizeMB)
	}
}

func TestNewSuiteRejectsAMarkerInsideEitherRunsOwnWriterSentinel(t *testing.T) {
	t.Parallel()
	b, fx := suiteClaimsFixture(t)
	fx.RunID, fx.RegistryRunID = "alpha-run", "bravo-run"
	for _, marker := range []string{"alpha", "bravo"} {
		candidate := fx
		candidate.CredentialMarker = marker
		if _, err := NewSuite(b, candidate); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("marker %q inside one run's writer sentinel: NewSuite = %v, want ErrInvalidConfig", marker, err)
		}
	}
}

type suiteClaimsContextRecorder struct {
	outcomes []domain.ConformanceOutcome
	ctxErrs  []error
}

func (r *suiteClaimsContextRecorder) RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error {
	r.outcomes = append(r.outcomes, record.Outcome)
	r.ctxErrs = append(r.ctxErrs, ctx.Err())
	return nil
}

func TestSuiteFullRecordsItsOutcomeUnderTheCallersContextNotTheCanceledBudget(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	rec := &suiteClaimsContextRecorder{}
	WithConformanceRecorder(rec)(s)
	scriptHappyProbes(s, rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	if len(rec.outcomes) != 2 || rec.outcomes[1] != domain.ConformancePassed {
		t.Fatalf("recorded outcomes = %v, want the marker then the pass", rec.outcomes)
	}
	if rec.ctxErrs[1] != nil {
		t.Errorf("outcome recorded under a done context: %v", rec.ctxErrs[1])
	}
}

type suiteClaimsWedgedRuntime struct {
	*fakeRuntime
	wedgeVolume string
	wedgeList   bool
}

func (w *suiteClaimsWedgedRuntime) CreateVolume(ctx context.Context, name string, sizeMB int64, labels []Label) error {
	if err := w.fakeRuntime.CreateVolume(ctx, name, sizeMB, labels); err != nil || name != w.wedgeVolume {
		return err
	}
	<-ctx.Done()
	return context.Cause(ctx)
}

func (w *suiteClaimsWedgedRuntime) ListVolumes(ctx context.Context) ([]VolumeSummary, error) {
	if w.wedgeList {
		w.wedgeList = false
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	return w.fakeRuntime.ListVolumes(ctx)
}

func TestSuiteFullEndsAWedgedRuntimeCallAtItsBudgetAndStillReapsBecauseTheReapIsDetached(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	s.b.rt = &suiteClaimsWedgedRuntime{fakeRuntime: rt, wedgeVolume: s.conformanceName(wardname.Cred)}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := s.Full(context.Background())
		if elapsed := time.Since(start); elapsed != s.suiteBudget() {
			t.Errorf("Full returned after %s, want the suite budget %s", elapsed, s.suiteBudget())
		}
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "ward suite passed its budget") {
			t.Errorf("Full = %v, want a deadline error naming the suite budget", err)
		}
	})
	s.assertReaped(t, rt)
}

func TestSuitePreJobEndsAWedgedRuntimeCallAtTheTeardownTimeout(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	s.b.rt = &suiteClaimsWedgedRuntime{fakeRuntime: rt, wedgeList: true}
	s.b.runtimeIdentity, _ = runtimeConfigurationIdentity(s.b.rt)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		err := s.PreJob(context.Background())
		if elapsed := time.Since(start); elapsed != s.b.cfg.TeardownTimeout {
			t.Errorf("PreJob returned after %s, want the teardown timeout %s", elapsed, s.b.cfg.TeardownTimeout)
		}
		wantCheckFailure(t, err, CheckPreJobProbe)
	})
}

const suiteClaimsBlockedNSLookup = `#!/bin/sh
if [ "$1" = "--help" ]; then
	printf '%s\n' 'Usage: nslookup [-type=QUERY_TYPE] [-debug] HOST [DNS_SERVER]'
	exit 0
fi
printf '%s\n' ';; connection timed out; no servers could be reached'
exit 1
`

func suiteClaimsNC(help string) string {
	return "#!/bin/sh\nif [ \"$1\" = \"-h\" ]; then\n\tprintf '%s\\n' " + help + "\n\texit 1\nfi\nexit 1\n"
}

func suiteClaimsRunNetworklessProbe(t *testing.T, tools map[string]string) (error, bool) {
	t.Helper()
	binDir := t.TempDir()
	execfixture.Write(t, filepath.Join(binDir, "sync"), []byte("#!/bin/sh\nexit 0\n"), 0o700)
	for name, body := range tools {
		execfixture.Write(t, filepath.Join(binDir, name), []byte(body), 0o700)
	}
	proofPath := filepath.Join(t.TempDir(), "networkless-proof.txt")
	cmd := osexec.Command("/bin/sh", "-c", networklessProbeScript("owner", proofPath)) //nolint:gosec // G204: runs the suite-owned probe under test
	cmd.Env = []string{"PATH=" + binDir}
	runErr := cmd.Run()
	_, statErr := os.Stat(proofPath)
	return runErr, statErr == nil
}

func TestNetworklessProbeRefusesAMissingToolRatherThanReportBlockedEgress(t *testing.T) {
	t.Parallel()
	validNC := suiteClaimsNC(`'Usage: nc [OPTIONS] HOST PORT' '-w SEC' '-z Zero-I/O mode'`)
	if err, proved := suiteClaimsRunNetworklessProbe(t, map[string]string{
		"nslookup": suiteClaimsBlockedNSLookup, "nc": validNC,
	}); err != nil || !proved {
		t.Fatalf("probe with both tools: err %v, proof written %t; want a written proof", err, proved)
	}
	for missing, tools := range map[string]map[string]string{
		"nc":       {"nslookup": suiteClaimsBlockedNSLookup},
		"nslookup": {"nc": validNC},
	} {
		if err, proved := suiteClaimsRunNetworklessProbe(t, tools); err == nil || proved {
			t.Errorf("probe without %s: err %v, proof written %t; want a failure and no proof", missing, err, proved)
		}
	}
}

func TestNetworklessProbeRequiresBothNcHelpMarkersBeforeTrustingAFailedConnect(t *testing.T) {
	t.Parallel()
	for name, help := range map[string]string{
		"no -w SEC": `'Usage: nc [OPTIONS] HOST PORT' '-z Zero-I/O mode'`,
		"no -z":     `'Usage: nc [OPTIONS] HOST PORT' '-w SEC'`,
	} {
		if err, proved := suiteClaimsRunNetworklessProbe(t, map[string]string{
			"nslookup": suiteClaimsBlockedNSLookup, "nc": suiteClaimsNC(help),
		}); err == nil || proved {
			t.Errorf("nc help %s: err %v, proof written %t; want a failure and no proof", name, err, proved)
		}
	}
}

func TestManifestHasContentRefusesANonRegularEntryCarryingTheExpectedDigest(t *testing.T) {
	t.Parallel()
	entries := expectedWriterManifest("conf-run").Entries
	if !manifestHasContent(entries, writerResultPath, writerSentinel("conf-run")+"\n") {
		t.Fatal("manifestHasContent refused the fixture's own regular entry")
	}
	for i := range entries {
		entries[i].Kind = export.EntrySymlink
	}
	if manifestHasContent(entries, writerResultPath, writerSentinel("conf-run")+"\n") {
		t.Error("manifestHasContent accepted a symlink entry carrying the sentinel's digest")
	}
}

func TestManifestFixtureMetadataMatchesRefusesSizeOrTargetDrift(t *testing.T) {
	t.Parallel()
	want := expectedWriterManifest("conf-run").Entries
	size := int64(1)
	target := "elsewhere"
	for name, drift := range map[string]func(*export.Entry){
		"size":   func(e *export.Entry) { e.Size = &size },
		"target": func(e *export.Entry) { e.Target = &target },
	} {
		got := slices.Clone(want)
		drift(&got[0])
		if manifestFixtureMetadataMatches(got, want) {
			t.Errorf("%s drift matched the fixture metadata", name)
		}
	}
}

func TestSuiteWriterExitCodesAvoidTheCodesOtherWardProbesUse(t *testing.T) {
	t.Parallel()
	for status := range writerSteps {
		if status == 85 || (status >= 91 && status <= 94) {
			t.Errorf("suite writer exit code %d collides with another ward probe's code", status)
		}
	}
}

func TestSuiteFullMountsTheCredentialVolumeReadOnlyAtTheTargetInTheWriterAndAudit(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	specs := map[string]ContainerSpec{}
	rt.onCreateContainer = func(spec ContainerSpec) error {
		specs[spec.Name] = spec
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	credVolume := s.conformanceName(wardname.Cred)
	for _, name := range []string{namesFor(s.fx.RunID).Agent, s.conformanceName(wardname.Audit)} {
		if !slices.ContainsFunc(specs[name].Mounts, func(m Mount) bool {
			return m.Source == credVolume && m.Target == s.fx.CredentialTarget && m.ReadOnly
		}) {
			t.Errorf("%s mounts = %+v, want %s read-only at %s", name, specs[name].Mounts, credVolume, s.fx.CredentialTarget)
		}
	}
}

func TestSuiteFullRefusesAnotherRunsAuditSentinel(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	happy := rt.onExport
	rt.onExport = func(id string, dest io.Writer) error {
		if id == s.conformanceName(wardname.Audit) {
			return writeProofArchive(dest, strings.TrimPrefix(auditMarkerPath(s.fx.RunID), "/"), auditSentinel("other-run")+"\n")
		}
		return happy(id, dest)
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckCredentialContainment)
}

func TestSuiteSeedAndAuditCommandsMeetAtTheCredentialTokenAndTheAuditGatesOnTheMarker(t *testing.T) {
	t.Parallel()
	b, fx := suiteClaimsFixture(t)
	fx.CredentialTarget = t.TempDir()
	s, err := NewSuite(b, fx)
	if err != nil {
		t.Fatalf("NewSuite = %v", err)
	}
	rt := b.rt.(*fakeRuntime)
	rt.exportTarPath = buildTar(t, writerArchive(t, s.fx.RunID))
	scriptRegistryExport(t, s, rt)
	scriptHappyProbes(s, rt)
	specs := map[string]ContainerSpec{}
	rt.onCreateContainer = func(spec ContainerSpec) error {
		specs[spec.Name] = spec
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	sentinelPath := filepath.Join(t.TempDir(), "audit-sentinel")
	seed := specs[s.conformanceName(wardname.Seed)].Command
	audit := specs[s.conformanceName(wardname.Audit)].Command
	if len(seed) != 3 || len(audit) != 3 {
		t.Fatalf("seed command %q, audit command %q: want sh -c scripts", seed, audit)
	}
	auditScript := strings.ReplaceAll(audit[2], shellQuote(auditMarkerPath(s.fx.RunID)), shellQuote(sentinelPath))
	run := func(script string) error {
		return osexec.Command("/bin/sh", "-c", script).Run() //nolint:gosec // G204: runs the suite-owned seed and audit scripts under test
	}
	if err := run(seed[2]); err != nil {
		t.Fatalf("seed script: %v", err)
	}
	if err := run(auditScript); err != nil {
		t.Fatalf("audit script over the seeded token: %v", err)
	}
	got, err := os.ReadFile(sentinelPath) //nolint:gosec // G304: the test-owned temp path the audit script writes its sentinel to
	if err != nil || string(got) != auditSentinel(s.fx.RunID)+"\n" {
		t.Fatalf("audit sentinel = %q, %v; want this run's sentinel", got, err)
	}
	if err := os.Remove(sentinelPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.CredentialTarget, credentialTokenFile), []byte("not-the-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(auditScript); err == nil {
		t.Error("audit script succeeded over a token that is not the seeded marker")
	}
	if _, err := os.Stat(sentinelPath); err == nil {
		t.Error("audit script wrote its sentinel over a token that is not the seeded marker")
	}
}

func TestSuiteVerifyReapedCountsAForeignReplacementAsAbsenceAndLeavesIt(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	name := s.conformanceName(wardname.PreJob)
	replaced := false
	rt.onDeleteContainer = func(id string) (bool, error) {
		if id != name || replaced {
			return false, nil
		}
		replaced = true
		rt.ctrs[name] = &fakeCtr{
			spec:    ContainerSpec{Name: name, Labels: []Label{{Key: "foreign", Value: "true"}}},
			created: "foreign-created",
		}
		return true, nil
	}
	if err := s.PreJob(context.Background()); err != nil {
		t.Fatalf("PreJob = %v, want nil with a foreign replacement at the name", err)
	}
	if !replaced {
		t.Fatal("PreJob never deleted its liveness container")
	}
	if c, ok := rt.ctrs[name]; !ok || c.created != "foreign-created" {
		t.Error("the foreign same-name replacement was removed")
	}
}

func TestSuiteFullKeepsACanceledRunsErrorRatherThanNamingTheWriterStep(t *testing.T) {
	t.Parallel()
	handoff := newHandoffFixture(t)
	handoff.journalled()
	seed := suiteSeed(t, handoff)
	b := handoff.backend(t)
	s, err := NewSuite(b, SuiteFixture{
		AgentImage:       "example.test/agent@sha256:" + strings.Repeat("1", 64),
		CredentialMarker: suiteMarker,
		RunID:            "conf-run",
		RegistryRunID:    "conf-run-registry",
		Seed:             seed,
	})
	if err != nil {
		t.Fatalf("NewSuite = %v", err)
	}
	handoff.rt.writerStatus = writerExitSeededMarker
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observer := namesFor(s.fx.RunID).WriterObserver
	observerDeleted := false
	handoff.rt.onDeleteContainer = func(id string) (bool, error) {
		observerDeleted = observerDeleted || id == observer
		return false, nil
	}
	handoff.rt.onListContainers = func(list []ContainerSummary) ([]ContainerSummary, error) {
		if observerDeleted {
			cancel()
		}
		return list, nil
	}
	err = s.Full(ctx)
	if !errors.Is(err, ErrHandoffCanceled) || strings.Contains(err.Error(), "suite writer exited with status") {
		t.Fatalf("Full = %v, want the handoff's cancellation, not a containment failure naming the writer step", err)
	}
}

func TestSuitePreJobStartsNoContainer(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	if err := s.PreJob(context.Background()); err != nil {
		t.Fatalf("PreJob = %v, want nil", err)
	}
	for _, call := range rt.calls {
		if strings.HasPrefix(call, "start-container ") {
			t.Errorf("PreJob booted a VM: %s", call)
		}
	}
}

func TestProbeSpecMatchesRefusesEachDriftedRealizedSurface(t *testing.T) {
	t.Parallel()
	spec := ContainerSpec{
		Name:            "probe",
		Image:           testConfig().ExporterImage,
		Command:         []string{"true"},
		NetworkDisabled: true,
	}
	realized := func() InspectReport {
		return InspectReport{
			ID:                      spec.Name,
			ImageReference:          spec.Image,
			Command:                 slices.Clone(spec.Command),
			WorkingDirectory:        "/",
			State:                   StateStopped,
			AllowlistFieldsObserved: true,
			NetworksObserved:        true,
			Env:                     []string{fixedContainerPathEnv},
		}
	}
	if !probeSpecMatches(realized(), spec) {
		t.Fatal("the exactly realized probe spec did not match")
	}
	for name, drift := range map[string]func(*InspectReport){
		"image":             func(r *InspectReport) { r.ImageReference = "example.test/other@sha256:" + strings.Repeat("2", 64) },
		"working directory": func(r *InspectReport) { r.WorkingDirectory = "/tmp" },
		"ssh":               func(r *InspectReport) { r.SSH = true },
		"allowlist unseen":  func(r *InspectReport) { r.AllowlistFieldsObserved = false },
	} {
		rep := realized()
		drift(&rep)
		if probeSpecMatches(rep, spec) {
			t.Errorf("realized report with drifted %s matched", name)
		}
	}
}

func TestIsAttachmentExclusionRequiresTheTopLevelCodeAndTheWholeStorageAttachmentSignal(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		"VZErrorDomain Code=1: the storage device attachment failed: underlying VZErrorDomain Code=2",
		"VZErrorDomain Code=2: The storage device is invalid",
	} {
		if isAttachmentExclusion(errors.New(msg)) {
			t.Errorf("isAttachmentExclusion(%q) = true, want false", msg)
		}
	}
}

func TestSuiteFullExclusionRequiresTheWriterObservedRunningBeforeTheSecondAttach(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	writer := s.conformanceName(wardname.ExclWriter)
	inspects := 0
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == writer {
			inspects++
			if inspects == 2 {
				rep.State = StateStopped
			}
		}
		return rep, nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckWriterVolumeExclusion)
}

func TestSuiteFullExclusionTreatsAFailedSecondCreateAsInconclusive(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	second := s.conformanceName(wardname.ExclSecond)
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == second {
			return errors.New("create refused")
		}
		return nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckWriterVolumeExclusion)
}

func TestSuiteFullExclusionRequiresTheSecondToRealizeTheReadOnlyMountBeforeStart(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	second := s.conformanceName(wardname.ExclSecond)
	inspects := 0
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == second {
			inspects++
			if inspects == 1 {
				for i := range rep.Mounts {
					rep.Mounts[i].ReadOnly = false
				}
			}
		}
		return rep, nil
	}
	wantCheckFailure(t, s.Full(context.Background()), CheckWriterVolumeExclusion)
}

func TestSuiteFullExclusionWriterRunsANonterminatingPayload(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	var command []string
	writer := s.conformanceName(wardname.ExclWriter)
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if spec.Name == writer {
			command = spec.Command
		}
		return nil
	}
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	if !slices.Equal(command, nonterminatingProbeCommand()) {
		t.Errorf("exclusion writer command = %q, want the nonterminating payload", command)
	}
}

func TestSuiteFullReapsTheExclusionVolumeAfterTheContainersThatHeldIt(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	scriptHappyProbes(s, rt)
	if err := s.Full(context.Background()); err != nil {
		t.Fatalf("Full = %v, want nil", err)
	}
	volume := rt.callIndex("delete-volume " + s.conformanceName(wardname.ExclWS))
	for _, holder := range []string{wardname.ExclWriter, wardname.ExclSecond} {
		if c := rt.callIndex("delete-container " + s.conformanceName(holder)); c < 0 || volume < c {
			t.Errorf("exclusion volume deleted at call %d, before or without %s at %d", volume, holder, c)
		}
	}
}

func TestBlobsContainMarkerScansOnlyBlobContentNotGateMetadata(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if found, err := blobsContainMarker(dir, suiteMarker); err != nil || found {
		t.Fatalf("export without blobs = (%t, %v), want absent", found, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"digest":"`+suiteMarker+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blobs", "sha256", "a"), []byte("clean"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := blobsContainMarker(dir, suiteMarker); err != nil || found {
		t.Errorf("marker only in manifest.json = (%t, %v), want absent", found, err)
	}
}

func TestDirMetadataContainsMarkerExcludesTheHostTempDirectoryItself(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "export-"+suiteMarker)
	if err := os.MkdirAll(filepath.Join(dir, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if found, err := dirMetadataContainsMarker(dir, suiteMarker); err != nil || found {
		t.Errorf("marker only in the host temp directory's name = (%t, %v), want absent", found, err)
	}
}

type suiteClaimsOutcomeFailingRecorder struct{}

func (suiteClaimsOutcomeFailingRecorder) RecordBackendConformance(_ context.Context, record domain.BackendConformance) error {
	if record.Outcome == domain.ConformancePassed {
		return errors.New("outcome store unavailable")
	}
	return nil
}

func TestSuiteFullFailsAndDeclaresNothingWhenOnlyTheOutcomeRecordFails(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	WithConformanceRecorder(suiteClaimsOutcomeFailingRecorder{})(s)
	scriptHappyProbes(s, rt)
	if err := s.Full(context.Background()); err == nil || !strings.Contains(err.Error(), "outcome store unavailable") {
		t.Fatalf("Full = %v, want the outcome record failure", err)
	}
	if capabilitiesFor(s.b, s.fx.AgentImage).Has(exec.CapNetworklessExport) {
		t.Error("a pass whose outcome was not recorded still declares its capability")
	}
}

func TestSuitePreJobCatchesASurvivorItsDirectInspectionCannotSee(t *testing.T) {
	t.Parallel()
	s, rt := newSuiteTest(t)
	name := s.conformanceName(wardname.PreJob)
	deleted := false
	rt.onDeleteContainer = func(id string) (bool, error) {
		deleted = deleted || id == name
		return id == name, nil
	}
	rt.onInspect = func(id string, rep InspectReport) (InspectReport, error) {
		if id == name && deleted {
			return InspectReport{}, errors.New("inspect unavailable")
		}
		return rep, nil
	}
	wantCheckFailure(t, s.PreJob(context.Background()), CheckTeardown)
}

func TestSuiteFullCatchesASurvivingVolumeThatOneObservationMisses(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]func(rt *fakeRuntime, volume string, deleted *bool){
		"inspect fails": func(rt *fakeRuntime, volume string, deleted *bool) {
			rt.onInspectVolume = func(name string, v VolumeSummary) (VolumeSummary, error) {
				if v.Name == "" || (name == volume && *deleted) {
					return VolumeSummary{}, errors.New("inspect unavailable")
				}
				return v, nil
			}
		},
		"listing omits": func(rt *fakeRuntime, volume string, deleted *bool) {
			rt.onListVolumes = func(list []VolumeSummary) ([]VolumeSummary, error) {
				if !*deleted {
					return list, nil
				}
				return slices.DeleteFunc(list, func(v VolumeSummary) bool { return v.Name == volume }), nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, rt := newSuiteTest(t)
			scriptHappyProbes(s, rt)
			volume := s.conformanceName(wardname.Cred)
			deleted := false
			rt.onDeleteVolume = func(name string) (bool, error) {
				deleted = deleted || name == volume
				return name == volume, nil
			}
			hide(rt, volume, &deleted)
			wantCheckFailure(t, s.Full(context.Background()), CheckTeardown)
		})
	}
}
