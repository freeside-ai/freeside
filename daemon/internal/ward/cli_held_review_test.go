package ward

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	freesideexec "github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

type cliHeldStandInProvider struct{ claudeReviewProvider }

func (cliHeldStandInProvider) credentialDelivery() reviewCredentialDelivery {
	return deliverCLIHeldHome
}

func (cliHeldStandInProvider) acceptsAuthMode(mode CodexAuthMode) bool {
	return mode == CodexAuthCLIHeld
}

func (cliHeldStandInProvider) snapshotCredentialName() string { return "" }

func (cliHeldStandInProvider) inspectAgentAuthSnapshot(CodexAuthMode, []byte) ([]byte, *time.Time, error) {
	return nil, nil, errors.New("a CLI-held provider inspects no credential")
}

func (cliHeldStandInProvider) newCredentialStrategy(lc *CodexReviewLifecycle) credentialStrategy {
	return cliHeldCredentialStrategy{lc: lc}
}

var testCLIHeldHome = ReviewHome{EnrollmentID: "agy-enrollment", Generation: 2, Volume: agyTestVolume}

const testCLIHeldIdentity domain.AuthIdentityID = "agy-reviewer"

func testCLIHeldReview(t *testing.T) (CodexReviewConfig, CodexReviewSpec) {
	t.Helper()
	cfg, req := testClaudeReview(t)
	cfg.ProviderEndpoints = codexAuthProviderEndpoints(CodexAuthCLIHeld)
	owner := testOwnershipLabel()
	volume := codexReviewSnapshotVolumeName(req.RunID)
	spec, err := buildReviewSnapshotObserverSpec(cliHeldStandInProvider{}, cfg, req.RunID, volume, owner)
	if err != nil {
		t.Fatal(err)
	}
	instrSum := sha256.Sum256(req.Instructions.Body)
	snapshot, err := observeReviewSnapshot(
		cliHeldStandInProvider{}, cfg, req.RunID, volume, owner, owner,
		VolumeSummary{
			Name: volume, Labels: slices.Clone(spec.Labels), LabelsObserved: true,
			CreationDate: "2026-08-03T12:00:02Z",
		},
		InspectReport{
			ID: spec.Name, ImageReference: spec.Image, Command: slices.Clone(spec.Command),
			WorkingDirectory: "/", State: StateStopped, AllowlistFieldsObserved: true,
			Mounts: slices.Clone(spec.Mounts), Env: []string{fixedContainerPathEnv},
			NetworksObserved: true, Labels: slices.Clone(spec.Labels), LabelsObserved: true,
			CreationDate: "2026-08-03T12:00:02Z",
		},
		fmt.Appendf(nil, "nonce=%s\nvalid=valid\ninstr=sha256:%x\n", owner.Value, instrSum),
	)
	if err != nil {
		t.Fatal(err)
	}
	home := testCLIHeldHome
	req.AuthMode, req.AuthIdentityID, req.AuthSnapshot = CodexAuthCLIHeld, testCLIHeldIdentity, ""
	req.Home, req.Snapshot = &home, snapshot
	return cfg, req
}

type fakeCLIHeldGate struct {
	*fakeLeaser
	refuse    error
	withdrawn error

	mu     sync.Mutex
	kinds  []domain.AntigravityCallKind
	lapsed []ReviewHome
}

func (g *fakeCLIHeldGate) RecordCLIHeldHomeLapse(_ context.Context, home ReviewHome, _ time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lapsed = append(g.lapsed, home)
	return nil
}

func (g *fakeCLIHeldGate) AcquireCLIHeldHomeRead(
	_ context.Context, home ReviewHome, identity domain.AuthIdentityID, kind domain.AntigravityCallKind,
	holder domain.InvocationID, now, expiresAt time.Time,
) (domain.CLIHeldHomeHold, error) {
	g.mu.Lock()
	g.kinds = append(g.kinds, kind)
	g.mu.Unlock()
	if g.refuse != nil {
		return domain.CLIHeldHomeHold{}, g.refuse
	}
	if !g.released && g.lease.HeldAt(now) {
		return domain.CLIHeldHomeHold{}, ErrCLIHeldHomeSigningIn
	}
	hold, err := g.grantRead(identity, holder, now, expiresAt)
	return homeHold(home, hold), err
}

func homeHold(home ReviewHome, hold domain.AuthStoreReadHold) domain.CLIHeldHomeHold {
	expiresAt := hold.ExpiresAt
	return domain.CLIHeldHomeHold{
		EnrollmentID: home.EnrollmentID, ExecutionHostID: domain.DaemonHostID, Holder: hold.Holder,
		Generation: home.Generation, AcquiredAt: hold.AcquiredAt, ExpiresAt: &expiresAt, ReleasedAt: hold.ReleasedAt,
	}
}

func (g *fakeCLIHeldGate) GetCLIHeldHomeRead(
	ctx context.Context, home ReviewHome, identity domain.AuthIdentityID, _ domain.AntigravityCallKind,
	holder domain.InvocationID,
) (domain.CLIHeldHomeHold, error) {
	if g.withdrawn != nil {
		return domain.CLIHeldHomeHold{}, g.withdrawn
	}
	hold, err := g.GetRead(ctx, identity, holder)
	return homeHold(home, hold), err
}

func (g *fakeCLIHeldGate) ReleaseCLIHeldHomeRead(
	ctx context.Context, hold domain.CLIHeldHomeHold, releasedAt time.Time,
) error {
	g.readMu.Lock()
	identity := g.readHolds[hold.Holder].AuthIdentityID
	g.readMu.Unlock()
	return g.ReleaseRead(ctx, identity, hold.Holder, hold.AcquiredAt, releasedAt)
}

type cliHeldRuntime struct {
	*fakeRuntime
	settings agyGuestPlay
	probe    agyGuestPlay
	guests   int
	probes   []ContainerSpec
}

func cliHeldTestHome() map[string][]byte { return map[string][]byte{"marker": []byte(agyTestMarker)} }

func echoingStatus(status int) agyGuestPlay {
	return func(_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
		echoHome(home, stdout)
		return status, nil
	}
}

func (r *cliHeldRuntime) mountsHome(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.ctrs[id]
	return ok && slices.ContainsFunc(c.spec.Mounts, func(m Mount) bool { return m.Source == testCLIHeldHome.Volume })
}

func (r *cliHeldRuntime) CopyIntoContainer(ctx context.Context, id, hostDir, targetDir string) error {
	if r.mountsHome(id) {
		r.t.Errorf("a file was copied into %q, which mounts the home", id)
		return errors.New("refused: copy")
	}
	return r.fakeRuntime.CopyIntoContainer(ctx, id, hostDir, targetDir)
}

func (r *cliHeldRuntime) ExecRead(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error) {
	if r.mountsHome(id) {
		r.t.Errorf("%q, which mounts the home, was read through exec", id)
		return nil, errors.New("refused: exec")
	}
	return r.fakeRuntime.ExecRead(ctx, id, argv, maxBytes)
}

func (r *cliHeldRuntime) ExportRootFS(ctx context.Context, id string, dest io.Writer, limit int64) error {
	if r.mountsHome(id) && !strings.HasPrefix(id, wardname.ReviewPrefix) {
		r.t.Errorf("%q, which mounts the home, was exported", id)
		return errors.New("refused: export")
	}
	return r.fakeRuntime.ExportRootFS(ctx, id, dest, limit)
}

func (r *cliHeldRuntime) Inspect(ctx context.Context, id string) (InspectReport, error) {
	rep, err := r.fakeRuntime.Inspect(ctx, id)
	if err != nil {
		return rep, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.ctrs[id]; ok {
		rep.Terminal, rep.TerminalObserved = c.spec.Terminal, true
	}
	return rep, nil
}

func (r *cliHeldRuntime) StartAttached(
	ctx context.Context, id string, _ io.Reader, stdout, stderr io.Writer,
) (int, error) {
	r.mu.Lock()
	r.record("start-attached %s", id)
	c, ok := r.ctrs[id]
	play := r.settings
	switch {
	case !ok:
		r.mu.Unlock()
		return 0, fmt.Errorf("container %q not found", id)
	case strings.HasSuffix(id, "-"+wardname.AgySettings):
		if !c.spec.NetworkDisabled {
			r.mu.Unlock()
			return 0, fmt.Errorf("the run-settings guest %q has a network", id)
		}
		r.guests++
	case strings.HasPrefix(id, wardname.LineupProbePrefix):
		r.probes = append(r.probes, c.spec)
		play = r.probe
	default:
		r.mu.Unlock()
		return 0, fmt.Errorf("unexpected attached start of %q", id)
	}
	c.started = true
	spec := c.spec
	r.mu.Unlock()
	if len(spec.Mounts) != 1 || !spec.Mounts[0].ReadOnly {
		return 0, fmt.Errorf("%q mounts %+v, want the home alone, read-only", id, spec.Mounts)
	}
	status, err := play(ctx, cliHeldTestHome(), strings.NewReader(""), discardIfNil(stdout), discardIfNil(stderr))
	r.mu.Lock()
	c.stopped = true
	r.mu.Unlock()
	return status, err
}

func (r *cliHeldRuntime) guestRuns() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.guests
}

type cliHeldStrategyFixture struct {
	rt       *cliHeldRuntime
	gate     *fakeCLIHeldGate
	strategy cliHeldCredentialStrategy
	cfg      CodexReviewConfig
	launch   CodexReviewLaunchSpec
}

func newCLIHeldStrategyFixture(t *testing.T) *cliHeldStrategyFixture {
	t.Helper()
	rt := &cliHeldRuntime{fakeRuntime: newFakeRuntime(t), settings: echoingStatus(0)}
	lc, err := newReviewLifecycle(cliHeldStandInProvider{}, rt, testConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	gate := &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}}
	home := testCLIHeldHome
	return &cliHeldStrategyFixture{
		rt: rt, gate: gate, strategy: cliHeldCredentialStrategy{lc: lc},
		cfg: CodexReviewConfig{CLIHeldHome: gate, Now: func() time.Time { return codexReviewEpoch }},
		launch: CodexReviewLaunchSpec{
			RunID: "review-1", Image: agyTestImage, AuthMode: CodexAuthCLIHeld,
			AuthIdentityID: testCLIHeldIdentity, Home: &home,
		},
	}
}

func TestCLIHeldReviewMountsTheHomeReadOnlyWithNoCredential(t *testing.T) {
	t.Parallel()
	provider := cliHeldStandInProvider{}
	cfg, req := testCLIHeldReview(t)
	spec, binding, err := buildReviewAgentSpec(provider, cfg, req)
	if err != nil {
		t.Fatalf("buildReviewAgentSpec: %v", err)
	}
	want := Mount{Type: MountVolume, Source: testCLIHeldHome.Volume, Target: claudeReviewHome, ReadOnly: true}
	if got := spec.Mounts[len(spec.Mounts)-1]; got != want {
		t.Fatalf("last mount = %+v, want the home %+v", got, want)
	}
	switch {
	case binding.AuthSnapshotDigest != "" || binding.AccessTokenExpiresAt != nil:
		t.Errorf("binding records a credential: digest %q, expiry %v", binding.AuthSnapshotDigest, binding.AccessTokenExpiresAt)
	case binding.AuthStoreMutationLeaseRequired || !binding.RefreshEndpointReachable:
		t.Errorf("binding posture = lease %v, refresh %v, want no lease and the endpoints reachable",
			binding.AuthStoreMutationLeaseRequired, binding.RefreshEndpointReachable)
	case binding.reviewHome() == nil || *binding.reviewHome() != testCLIHeldHome || !binding.HomeReadOnly:
		t.Errorf("binding home = %+v read-only %v, want %+v read-only", binding.reviewHome(), binding.HomeReadOnly, testCLIHeldHome)
	}
	if err := binding.validatePrepared(provider); err != nil {
		t.Fatalf("validatePrepared: %v", err)
	}
	if err := validateReviewAgentSpec(provider, cfg, req, spec, binding); err != nil {
		t.Fatalf("validateReviewAgentSpec: %v", err)
	}

	writable := spec
	writable.Mounts = slices.Clone(spec.Mounts)
	writable.Mounts[len(writable.Mounts)-1].ReadOnly = false
	if err := validateReviewAgentSpec(provider, cfg, req, writable, binding); err == nil {
		t.Error("a writable home mount was accepted")
	}
	moved := binding
	moved.HomeGeneration++
	if err := validateReviewAgentSpec(provider, cfg, req, spec, moved); err == nil {
		t.Error("a binding naming another generation was accepted")
	}
	digested := binding
	digested.AuthSnapshotDigest = "sha256:" + strings.Repeat("d", 64)
	if err := digested.validatePrepared(provider); err == nil {
		t.Error("a CLI-held binding recording an auth digest was accepted")
	}
	leased := binding
	leased.AuthStoreMutationLeaseRequired = true
	if err := leased.validatePrepared(provider); err == nil {
		t.Error("a CLI-held binding requiring the mutation lease was accepted")
	}
}

func TestReviewCredentialSourceFollowsDelivery(t *testing.T) {
	t.Parallel()
	home := testCLIHeldHome
	noGeneration := ReviewHome{EnrollmentID: home.EnrollmentID, Volume: home.Volume}
	credential := NewReviewCredential([]byte(testClaudeSetupToken))
	for _, tc := range []struct {
		name       string
		provider   reviewProvider
		mode       CodexAuthMode
		snapshot   string
		credential *ReviewCredential
		home       *ReviewHome
		ok         bool
	}{
		{"snapshot delivery", claudeReviewProvider{}, CodexAuthSetupToken, "token", nil, nil, true},
		{"snapshot delivery with a home", claudeReviewProvider{}, CodexAuthSetupToken, "token", nil, &home, false},
		{"CLI-held home", cliHeldStandInProvider{}, CodexAuthCLIHeld, "", nil, &home, true},
		{"CLI-held with a snapshot", cliHeldStandInProvider{}, CodexAuthCLIHeld, "token", nil, &home, false},
		{"CLI-held with a credential", cliHeldStandInProvider{}, CodexAuthCLIHeld, "", &credential, &home, false},
		{"CLI-held with no home", cliHeldStandInProvider{}, CodexAuthCLIHeld, "", nil, nil, false},
		{"CLI-held in another mode", cliHeldStandInProvider{}, CodexAuthSetupToken, "", nil, &home, false},
		{"CLI-held home with no generation", cliHeldStandInProvider{}, CodexAuthCLIHeld, "", nil, &noGeneration, false},
	} {
		err := checkReviewCredentialSource(tc.provider, tc.mode, tc.snapshot, tc.credential, tc.home)
		if (err == nil) != tc.ok {
			t.Errorf("%s: checkReviewCredentialSource = %v, want ok %v", tc.name, err, tc.ok)
		}
	}
}

func TestReviewSnapshotProofCarriesAuthOnlyForADeliveredCredential(t *testing.T) {
	t.Parallel()
	auth, instr := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	withAuth := []byte("nonce=n\nvalid=valid\nauth=" + auth + "\ninstr=" + instr + "\n")
	instructionOnly := []byte("nonce=n\nvalid=valid\ninstr=" + instr + "\n")
	if got, _, err := parseCodexReviewSnapshotProof(withAuth, "n", true); err != nil || got != auth {
		t.Errorf("delivered credential's proof = (%q, %v), want its digest", got, err)
	}
	if got, gotInstr, err := parseCodexReviewSnapshotProof(instructionOnly, "n", false); err != nil || got != "" || gotInstr != instr {
		t.Errorf("CLI-held proof = (%q, %q, %v), want the instruction alone", got, gotInstr, err)
	}
	if _, _, err := parseCodexReviewSnapshotProof(withAuth, "n", false); err == nil {
		t.Error("a CLI-held review accepted a proof naming a credential")
	}
	if _, _, err := parseCodexReviewSnapshotProof(instructionOnly, "n", true); err == nil {
		t.Error("a snapshot delivery accepted a proof with no credential")
	}
}

func TestCLIHeldReviewEgressIsTheAntigravityHosts(t *testing.T) {
	t.Parallel()
	want := []string{"oauth2.googleapis.com:443", "daily-cloudcode-pa.googleapis.com:443", "www.googleapis.com:443"}
	if got := codexAuthProviderEndpoints(CodexAuthCLIHeld); !slices.Equal(got, want) {
		t.Fatalf("CLI-held egress = %v, want %v", got, want)
	}
}

func TestCLIHeldReviewLeaseSharesTheHome(t *testing.T) {
	t.Parallel()
	fx := newCLIHeldStrategyFixture(t)
	ctx := context.Background()
	first, err := fx.strategy.acquireLease(ctx, fx.cfg, fx.launch)
	if err != nil {
		t.Fatalf("first launch: %v", err)
	}
	second := fx.launch
	second.RunID = "review-2"
	other, err := fx.strategy.acquireLease(ctx, fx.cfg, second)
	if err != nil {
		t.Fatalf("second launch beside the first: %v", err)
	}
	if got := fx.gate.liveReadHolds(); got != 2 {
		t.Fatalf("live read holds = %d, want 2", got)
	}
	if got := fx.rt.guestRuns(); got != 2 {
		t.Errorf("run-settings guest ran %d times, want once per launch", got)
	}
	if !slices.Equal(fx.gate.kinds, []domain.AntigravityCallKind{domain.AntigravityCallReview, domain.AntigravityCallReview}) {
		t.Errorf("gate call kinds = %v, want review for both", fx.gate.kinds)
	}
	if err := first.verifyStillAdmissible(ctx); err != nil {
		t.Fatalf("a held lease refused start: %v", err)
	}
	if err := first.release(ctx); err != nil {
		t.Fatalf("release: %v", err)
	}
	if err := first.release(ctx); err != nil {
		t.Errorf("a second release = %v, want nil", err)
	}
	if got := fx.gate.liveReadHolds(); got != 1 {
		t.Errorf("live read holds after one release = %d, want the other launch's", got)
	}
	if err := first.verifyStillAdmissible(ctx); err == nil {
		t.Error("a released lease still admits a start")
	}
	if err := other.verifyStillAdmissible(ctx); err != nil {
		t.Errorf("the other launch's lease ended with the first: %v", err)
	}
}

func TestCLIHeldReviewLeaseRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(*cliHeldStrategyFixture)
		want    error
		guest   bool
	}{
		{"a sign-in holds the home", func(fx *cliHeldStrategyFixture) {
			fx.gate.lease = domain.AuthStoreMutationLease{
				AuthIdentityID: testCLIHeldIdentity, AcquiredAt: codexReviewEpoch, ExpiresAt: codexReviewEpoch.Add(time.Hour),
			}
		}, ErrCLIHeldHomeSigningIn, false},
		{"the gate refuses", func(fx *cliHeldStrategyFixture) {
			fx.gate.refuse = ErrCLIHeldHomeMoved
		}, ErrCLIHeldHomeMoved, false},
		{"another container writes the home", func(fx *cliHeldStrategyFixture) {
			if err := fx.rt.CreateContainer(context.Background(), ContainerSpec{
				Name: "freeside-agy-writer", Image: agyTestImage, Size: DefaultLaunchSize(LaunchReview),
				Mounts: []Mount{{Type: MountVolume, Source: testCLIHeldHome.Volume, Target: "/home"}},
			}); err != nil {
				panic(err)
			}
		}, ErrCLIHeldHomeWritable, false},
		{"credits are on", func(fx *cliHeldStrategyFixture) {
			fx.rt.settings = echoingStatus(antigravityCreditsFound)
		}, ErrAntigravityCreditsOn, true},
		{"the settings are unreadable", func(fx *cliHeldStrategyFixture) {
			fx.rt.settings = echoingStatus(4)
		}, ErrAntigravitySettingsUnreadable, true},
		{"a workspace is trusted", func(fx *cliHeldStrategyFixture) {
			fx.rt.settings = echoingStatus(antigravityTrustFound)
		}, ErrAntigravityTrustedWorkspace, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newCLIHeldStrategyFixture(t)
			tc.arrange(fx)
			lease, err := fx.strategy.acquireLease(context.Background(), fx.cfg, fx.launch)
			if !errors.Is(err, tc.want) || lease != nil {
				t.Fatalf("acquireLease = (%v, %v), want %v", lease, err, tc.want)
			}
			if strings.Contains(err.Error(), agyTestMarker) {
				t.Errorf("the refusal carries the home's bytes: %v", err)
			}
			if got := fx.gate.liveReadHolds(); got != 0 {
				t.Errorf("a refused launch left %d read holds", got)
			}
			if ran := fx.rt.guestRuns() > 0; ran != tc.guest {
				t.Errorf("run-settings guest ran = %v, want %v", ran, tc.guest)
			}
		})
	}
}

func TestCLIHeldReviewLaunchReleasesItsHoldOnceRunning(t *testing.T) {
	t.Parallel()
	cfg, req := testCLIHeldReview(t)
	lifecycle, rt, cfg, launchSpec, journal := testReviewLifecycle(t, cliHeldStandInProvider{}, cfg, req)
	launchSpec.Home = cloneReviewHome(req.Home)
	gate := &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}}
	cfg.CLIHeldHome = gate
	attaching := &cliHeldRuntime{fakeRuntime: rt, settings: echoingStatus(0)}
	lifecycle.rt = attaching
	var mounting []ContainerSpec
	rt.onCreateContainer = func(spec ContainerSpec) error {
		if slices.ContainsFunc(spec.Mounts, func(m Mount) bool { return m.Source == testCLIHeldHome.Volume }) {
			mounting = append(mounting, spec)
		}
		return nil
	}
	heldAtStart := -1
	rt.onStart = func(id string) error {
		if id == reviewContainerName(cliHeldStandInProvider{}, launchSpec.RunID) {
			heldAtStart = gate.liveReadHolds()
		}
		return nil
	}
	launch, err := lifecycle.CodexReview(context.Background(), cfg, launchSpec)
	if err != nil {
		t.Fatalf("CodexReview: %v", err)
	}
	t.Cleanup(func() { _ = launch.Close() })
	if heldAtStart != 1 {
		t.Fatalf("read holds at the review's start = %d, want its own", heldAtStart)
	}
	if got := gate.liveReadHolds(); got != 0 {
		t.Errorf("read holds once the review runs = %d, want none", got)
	}
	if got := launch.Binding.reviewHome(); got == nil || *got != testCLIHeldHome {
		t.Errorf("started binding home = %+v, want %+v", got, testCLIHeldHome)
	}
	reviewName := reviewContainerName(cliHeldStandInProvider{}, launchSpec.RunID)
	if len(mounting) != 2 || !strings.HasSuffix(mounting[0].Name, "-"+wardname.AgySettings) || mounting[1].Name != reviewName {
		t.Fatalf("containers mounting the home = %d, want the settings guest then the review", len(mounting))
	}
	for _, spec := range mounting {
		for _, m := range spec.Mounts {
			if m.Source == testCLIHeldHome.Volume && !m.ReadOnly {
				t.Errorf("%s mounts the home writable", spec.Name)
			}
		}
	}
	if recorded, err := json.Marshal(journal.binding); err != nil || strings.Contains(string(recorded), agyTestMarker) {
		t.Errorf("the journal binding carries the home's bytes (%v)", err)
	}
	if err := refuseHomeInUse(context.Background(), attaching, testCLIHeldHome.Volume); !errors.Is(err, ErrAntigravityHomeInUse) {
		t.Errorf("a sign-in beside the running review = %v, want %v", err, ErrAntigravityHomeInUse)
	}
}

func newCLIHeldProbe(
	t *testing.T, now func() time.Time,
) (*cliHeldRuntime, LineupProbe, *fakeCLIHeldGate, func(context.Context) error) {
	t.Helper()
	rt := &cliHeldRuntime{
		fakeRuntime: newFakeRuntime(t), settings: agyStatus(0),
		probe: func(_ context.Context, _ map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
			_, _ = io.WriteString(stdout, "pong\n")
			return 0, nil
		},
	}
	gate := &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}}
	credential, release, err := CLIHeldHomeProbeCredential(
		t.Context(), gate, testCLIHeldHome, testCLIHeldIdentity, now,
	)
	if err != nil {
		t.Fatal(err)
	}
	return rt, LineupProbe{
		Harness: domain.HarnessClientClaudeCode, Image: agyTestImage, Shape: LineupProbeWord, Credential: credential,
	}, gate, release
}

func TestProbeLineupHomeMountsTheHomeReadOnlyAndCopiesNothing(t *testing.T) {
	t.Parallel()
	rt, p, gate, release := newCLIHeldProbe(t, func() time.Time { return codexReviewEpoch })
	if !slices.Equal(gate.kinds, []domain.AntigravityCallKind{domain.AntigravityCallProofLaunch}) {
		t.Errorf("gate call kinds = %v, want proof_launch", gate.kinds)
	}
	out, err := probeLineupHome(
		t.Context(), rt, cliHeldStandInProvider{}, p, []string{"agy", "ping"}, nil, Config{Sleep: noWaitSleep},
	)
	if err != nil {
		t.Fatalf("probeLineupHome: %v", err)
	}
	if string(out.Stdout) != "pong\n" || out.ExitStatus != 0 {
		t.Errorf("output = %q status %d, want the call's", out.Stdout, out.ExitStatus)
	}
	if rt.guestRuns() != 1 || len(rt.probes) != 1 {
		t.Fatalf("ran %d settings guests and %d probes, want one of each", rt.guestRuns(), len(rt.probes))
	}
	want := Mount{Type: MountVolume, Source: testCLIHeldHome.Volume, Target: claudeReviewHome, ReadOnly: true}
	if spec := rt.probes[0]; len(spec.Mounts) != 1 || spec.Mounts[0] != want || spec.Network == "" {
		t.Errorf("probe spec mounts %+v on %q, want %+v on its egress network", spec.Mounts, spec.Network, want)
	}
	rt.mu.Lock()
	left := len(rt.ctrs) + len(rt.nets)
	rt.mu.Unlock()
	if left != 0 {
		t.Errorf("left %d containers and networks behind", left)
	}
	if err := release(t.Context()); err != nil || gate.liveReadHolds() != 0 {
		t.Errorf("release = %v with %d holds live, want none", err, gate.liveReadHolds())
	}
}

func TestProbeLineupHomeRefusesAHomeBeingWritten(t *testing.T) {
	t.Parallel()
	rt, p, _, release := newCLIHeldProbe(t, func() time.Time { return codexReviewEpoch })
	t.Cleanup(func() { _ = release(context.Background()) })
	if err := rt.CreateContainer(t.Context(), ContainerSpec{
		Name: "freeside-agy-writer", Image: agyTestImage, Size: DefaultLaunchSize(LaunchReview),
		Mounts: []Mount{{Type: MountVolume, Source: testCLIHeldHome.Volume, Target: "/home"}},
	}); err != nil {
		t.Fatal(err)
	}
	_, err := probeLineupHome(
		t.Context(), rt, cliHeldStandInProvider{}, p, []string{"agy", "ping"}, nil, Config{Sleep: noWaitSleep},
	)
	if !errors.Is(err, ErrCLIHeldHomeWritable) {
		t.Fatalf("probeLineupHome = %v, want %v", err, ErrCLIHeldHomeWritable)
	}
	if rt.guestRuns() != 0 || len(rt.probes) != 0 {
		t.Errorf("ran %d settings guests and %d probes, want none", rt.guestRuns(), len(rt.probes))
	}
}

func TestProbeLineupHomeRefusesOnceItsHoldEnds(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	at := codexReviewEpoch
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return at }
	rt, p, _, release := newCLIHeldProbe(t, now)
	t.Cleanup(func() { _ = release(context.Background()) })
	rt.settings = func(context.Context, map[string][]byte, io.Reader, io.Writer, io.Writer) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(cliHeldProbeHoldWindow)
		return 0, nil
	}
	_, err := probeLineupHome(
		t.Context(), rt, cliHeldStandInProvider{}, p, []string{"agy", "ping"}, nil, Config{Sleep: noWaitSleep},
	)
	if !errors.Is(err, ErrLeaseWindowEnded) {
		t.Fatalf("probeLineupHome = %v, want %v", err, ErrLeaseWindowEnded)
	}
	if len(rt.probes) != 0 {
		t.Errorf("started %d probes, want none", len(rt.probes))
	}
	for name := range rt.ctrs {
		t.Errorf("container %q left behind", name)
	}
}

func TestCLIHeldStartDeadlineIsTheHoldsRemainderOnTheProcessClock(t *testing.T) {
	t.Parallel()
	fx := newCLIHeldStrategyFixture(t)
	lease, err := fx.strategy.acquireLease(t.Context(), fx.cfg, fx.launch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.release(context.Background()) })
	before := time.Now()
	startCtx, cancel, err := lease.(*cliHeldHomeLease).reserveStartAdmission(t.Context())
	if err != nil {
		t.Fatalf("reserveStartAdmission: %v", err)
	}
	defer cancel()
	deadline, ok := startCtx.Deadline()
	if !ok || startCtx.Err() != nil || deadline.Before(before.Add(cliHeldReviewHoldWindow)) ||
		deadline.After(time.Now().Add(cliHeldReviewHoldWindow)) {
		t.Fatalf("start deadline = %v (set %v, err %v), want the hold's window from now on the process clock",
			deadline, ok, startCtx.Err())
	}
}

func TestCLIHeldHoldPastItsWindowNeedsNoRelease(t *testing.T) {
	t.Parallel()
	fx := newCLIHeldStrategyFixture(t)
	lease, err := fx.strategy.acquireLease(t.Context(), fx.cfg, fx.launch)
	if err != nil {
		t.Fatal(err)
	}
	fx.gate.onReleaseRead = func(domain.AuthIdentityID, domain.InvocationID, time.Time, time.Time) error {
		return fmt.Errorf("%w: the window ended", ErrLeaseWindowEnded)
	}
	if err := lease.release(t.Context()); err != nil {
		t.Fatalf("release past the window = %v, want nil", err)
	}
}

func TestCLIHeldLaunchRechecksTheApprovalBeforeStart(t *testing.T) {
	t.Parallel()
	t.Run("review", func(t *testing.T) {
		t.Parallel()
		fx := newCLIHeldStrategyFixture(t)
		lease, err := fx.strategy.acquireLease(t.Context(), fx.cfg, fx.launch)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lease.release(context.Background()) })
		fx.gate.withdrawn = domain.ErrAntigravityCallNotApproved
		if err := lease.verifyStillAdmissible(t.Context()); !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("verifyStillAdmissible = %v, want %v", err, domain.ErrAntigravityCallNotApproved)
		}
	})
	t.Run("lineup probe", func(t *testing.T) {
		t.Parallel()
		rt, p, gate, release := newCLIHeldProbe(t, func() time.Time { return codexReviewEpoch })
		t.Cleanup(func() { _ = release(context.Background()) })
		rt.settings = func(context.Context, map[string][]byte, io.Reader, io.Writer, io.Writer) (int, error) {
			gate.withdrawn = domain.ErrAntigravityCallNotApproved
			return 0, nil
		}
		_, err := probeLineupHome(
			t.Context(), rt, cliHeldStandInProvider{}, p, []string{"agy", "ping"}, nil, Config{Sleep: noWaitSleep},
		)
		if !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
			t.Fatalf("probeLineupHome = %v, want %v", err, domain.ErrAntigravityCallNotApproved)
		}
		if len(rt.probes) != 0 {
			t.Errorf("started %d probes, want none", len(rt.probes))
		}
	})
}

func TestAntigravityRunSettingsScript(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		settings func(path string) error
		want     int
	}{
		{"no settings file", func(string) error { return nil }, 0},
		{"plain settings", func(p string) error { return os.WriteFile(p, []byte(`{"theme":"dark"}`), 0o600) }, 0},
		{"a trusted workspace", func(p string) error {
			return os.WriteFile(p, []byte(`{"trustedWorkspaces":["/w"],"useG1Credits":true}`), 0o600)
		}, antigravityTrustFound},
		{"credits on", func(p string) error { return os.WriteFile(p, []byte(`{"useG1Credits":true}`), 0o600) }, antigravityCreditsFound},
		{"a directory", func(p string) error { return os.Mkdir(p, 0o700) }, antigravityTrustUnreadable},
		{"a dangling link", func(p string) error { return os.Symlink(p+".missing", p) }, antigravityTrustUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			settings := filepath.Join(t.TempDir(), "settings.json")
			if err := tc.settings(settings); err != nil {
				t.Fatal(err)
			}
			script := strings.Replace(antigravityRunSettingsScript,
				"f="+antigravitySettingsFile, "f="+shellQuote(settings), 1)
			if script == antigravityRunSettingsScript {
				t.Fatal("the script does not start by naming the settings file")
			}
			err := exec.CommandContext(t.Context(), "/bin/sh", "-c", script).Run() //nolint:gosec // G204: the script under test
			status := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				status = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if status != tc.want {
				t.Errorf("status = %d, want %d", status, tc.want)
			}
		})
	}
}

func TestCLIHeldReviewLaunchesTheAdmittedHome(t *testing.T) {
	t.Parallel()
	source := &CodexReviewSource{cfg: CodexReviewSourceConfig{
		AuthIdentityID: "codex-reviewer", AuthSnapshot: "auth.json", provider: cliHeldStandInProvider{},
	}}
	admission := testReviewAdmission("run-cli-held")
	admission.AuthIdentityID = "agy-reviewer"
	admission.AgentBinding.EnrollmentID = testCLIHeldHome.EnrollmentID
	admission.AgentBinding.EnrollmentGeneration = testCLIHeldHome.Generation
	admission.AgentBinding.AuthStoreVolume = testCLIHeldHome.Volume
	launch, err := source.requestLaunch(t.Context(), freesideexec.ReviewRequest{Admission: admission})
	switch {
	case err != nil:
		t.Fatal(err)
	case launch.home == nil || *launch.home != testCLIHeldHome:
		t.Errorf("launch home = %+v, want the admission's %+v", launch.home, testCLIHeldHome)
	case launch.identity != "agy-reviewer" || launch.snapshot != "" || launch.credential != nil:
		t.Errorf("launch = %+v, want the admission's identity with no snapshot or credential", launch)
	}
	for _, unbind := range []func(*domain.ReviewAdmission){
		func(a *domain.ReviewAdmission) { a.AgentBinding.AuthStoreVolume = "" },
		func(a *domain.ReviewAdmission) { a.AgentBinding.EnrollmentGeneration = 0 },
		func(a *domain.ReviewAdmission) { a.AgentBinding.EnrollmentID = "" },
	} {
		unbound := admission
		unbind(&unbound)
		if _, err := source.requestLaunch(t.Context(), freesideexec.ReviewRequest{Admission: unbound}); !errors.Is(
			err, ErrInvalidCodexReviewSpec) {
			t.Fatalf("admission without a home = %v, want an invalid spec", err)
		}
	}
}
