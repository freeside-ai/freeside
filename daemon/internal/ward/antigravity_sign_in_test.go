package ward

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	agyTestImage  = "registry.example/agent-agy@sha256:" + "3333333333333333333333333333333333333333333333333333333333333333"
	agyTestVolume = "agy-home-main"
	// agyTestMarker stands for the CLI's token: the stand-in plants it in
	// every home, and its guests echo every home file into their output.
	agyTestMarker = "agy-home-marker-7f3c9e0b5d2a4c61"
	agySignInFile = ".gemini/antigravity-cli/token"
	agySettings   = ".gemini/antigravity-cli/settings.json"
)

// agyGuestPlay plays one guest's command against a view of its home. A
// read-only mount's view is a copy whose writes are discarded.
type agyGuestPlay func(ctx context.Context, home map[string][]byte, stdin io.Reader, stdout, stderr io.Writer) (int, error)

// agyStandIn is an AttachedRuntime whose guests are scripted by role. It
// reports the terminal setting inspect carries, and refuses every call that
// would read a container's files.
type agyStandIn struct {
	*fakeRuntime
	homeMu sync.Mutex
	homes  map[string]map[string][]byte
	guests map[string]agyGuestPlay
	// specs is every container created; roles every guest started, in order.
	specs []ContainerSpec
	roles []string
}

func newAgyStandIn(t *testing.T) *agyStandIn {
	t.Helper()
	s := &agyStandIn{
		fakeRuntime: newFakeRuntime(t),
		homes:       map[string]map[string][]byte{},
		guests: map[string]agyGuestPlay{
			wardname.AgySignIn: agySignIn,
			wardname.AgyTrust:  agyTrust,
			wardname.AgyCheck:  agyCheck,
			wardname.AgyTier:   agyTier("Google AI Pro"),
		},
	}
	s.onCreateContainer = func(spec ContainerSpec) error {
		s.specs = append(s.specs, spec)
		return nil
	}
	return s
}

// seedHome plants the marker, and any other files, in the volume's home.
func (s *agyStandIn) seedHome(volume string, files map[string][]byte) {
	s.homeMu.Lock()
	defer s.homeMu.Unlock()
	home := map[string][]byte{"marker": []byte(agyTestMarker)}
	maps.Copy(home, files)
	s.homes[volume] = home
}

func (s *agyStandIn) home(volume string) map[string][]byte {
	s.homeMu.Lock()
	defer s.homeMu.Unlock()
	return maps.Clone(s.homes[volume])
}

func (s *agyStandIn) Inspect(ctx context.Context, id string) (InspectReport, error) {
	rep, err := s.fakeRuntime.Inspect(ctx, id)
	if err != nil {
		return rep, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.ctrs[id]; ok {
		rep.Terminal, rep.TerminalObserved = c.spec.Terminal, true
	}
	return rep, nil
}

func (s *agyStandIn) ExportRootFS(context.Context, string, io.Writer, int64) error {
	s.t.Error("an Antigravity guest's filesystem was exported")
	return errors.New("refused: export")
}

func (s *agyStandIn) CopyIntoContainer(context.Context, string, string, string) error {
	s.t.Error("a file was copied into an Antigravity guest")
	return errors.New("refused: copy")
}

func (s *agyStandIn) ExecRead(context.Context, string, []string, int) ([]byte, error) {
	s.t.Error("an Antigravity guest was read through exec")
	return nil, errors.New("refused: exec")
}

func (s *agyStandIn) StartAttached(
	ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer,
) (int, error) {
	s.mu.Lock()
	s.record("start-attached %s", id)
	c, ok := s.ctrs[id]
	if !ok {
		s.mu.Unlock()
		return 0, fmt.Errorf("container %q not found", id)
	}
	c.started = true
	spec := c.spec
	s.mu.Unlock()

	role := strings.TrimPrefix(id, wardname.AntigravityGuestPrefix)[13:]
	s.roles = append(s.roles, role)
	mount := spec.Mounts[0]
	view := s.home(mount.Source)
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	status, err := s.guests[role](ctx, view, stdin, discardIfNil(stdout), discardIfNil(stderr))
	if !mount.ReadOnly {
		s.homeMu.Lock()
		s.homes[mount.Source] = view
		s.homeMu.Unlock()
	}
	s.mu.Lock()
	c.stopped = true
	s.mu.Unlock()
	return status, err
}

// echoHome writes every file of the home, as a CLI that prints what it holds
// would; nothing a guest prints may reach Freeside's output.
func echoHome(home map[string][]byte, w io.Writer) {
	for _, name := range slices.Sorted(maps.Keys(home)) {
		_, _ = fmt.Fprintf(w, "%s=%s\n", name, home[name])
	}
}

// agySignIn reads the pasted code and writes a token; with no code it
// signs nothing in.
func agySignIn(_ context.Context, home map[string][]byte, stdin io.Reader, stdout, _ io.Writer) (int, error) {
	_, _ = fmt.Fprintln(stdout, "Open https://accounts.example/o/oauth2 and paste the authorization code:")
	code, _ := io.ReadAll(stdin)
	if strings.TrimSpace(string(code)) == "" {
		return 1, nil
	}
	home[agySignInFile] = []byte(agyTestMarker + "-token")
	return 0, nil
}

func agyTrust(_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
	echoHome(home, stdout)
	if bytes.Contains(home[agySettings], []byte("trustedWorkspaces")) {
		return antigravityTrustFound, nil
	}
	return 0, nil
}

func agyCheck(_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
	echoHome(home, stdout)
	if _, ok := home[agySignInFile]; ok {
		return 0, nil
	}
	_, _ = fmt.Fprintln(stdout, "Please sign in to use Antigravity.")
	return 1, nil
}

// agyTier answers the ACP conversation: initialize, then session/new with
// the tier, or -32000 when the home holds no token. Every answer and a
// notification between them carry the home's bytes.
func agyTier(tier string) agyGuestPlay {
	return func(_ context.Context, home map[string][]byte, stdin io.Reader, stdout, _ io.Writer) (int, error) {
		var echoed bytes.Buffer
		echoHome(home, &echoed)
		leak, _ := json.Marshal(echoed.String())
		lines := bufio.NewScanner(stdin)
		for lines.Scan() {
			var request struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			if err := json.Unmarshal(lines.Bytes(), &request); err != nil {
				return 2, nil
			}
			switch {
			case request.Method == "initialize":
				_, _ = fmt.Fprintf(stdout, `{"jsonrpc":"2.0","id":%d,"result":{"protocolVersion":1,"home":%s}}`+"\n", request.ID, leak)
			case home[agySignInFile] == nil:
				_, _ = fmt.Fprintf(stdout, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":%s}}`+"\n", request.ID, leak)
			default:
				_, _ = fmt.Fprintf(stdout, `{"jsonrpc":"2.0","method":"session/update","params":{"home":%s}}`+"\n", leak)
				_, _ = fmt.Fprintf(stdout, `{"jsonrpc":"2.0","id":%d,"result":{"sessionId":%s,"_meta":{"antigravity":{"tier":{"name":%q}}}}}`+"\n",
					request.ID, leak, tier)
			}
		}
		return 0, nil
	}
}

// agyHang never exits on its own, as a guest the CLI wedged would not.
func agyHang(ctx context.Context, _ map[string][]byte, _ io.Reader, _, _ io.Writer) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func agyStatus(status int) agyGuestPlay {
	return func(context.Context, map[string][]byte, io.Reader, io.Writer, io.Writer) (int, error) {
		return status, nil
	}
}

func agyTestConfig() Config { return Config{Sleep: noWaitSleep} }

func agyTestHome(rt *agyStandIn) AntigravityHome {
	return AntigravityHome{Runtime: rt, Image: agyTestImage, Volume: agyTestVolume, config: agyTestConfig()}
}

// agyEnrollFixture wires EnrollAntigravity to the stand-in and the fake
// store and leaser the Claude enrollment tests use.
type agyEnrollFixture struct {
	rt             *agyStandIn
	store          *fakeAgyEnrollmentStore
	leaser         *fakeLeaser
	stdout, stderr bytes.Buffer
	cfg            AntigravityEnrollmentConfig
}

func newAgyEnrollFixture(t *testing.T) *agyEnrollFixture {
	t.Helper()
	fx := &agyEnrollFixture{rt: newAgyStandIn(t), leaser: &fakeLeaser{}}
	fx.store = &fakeAgyEnrollmentStore{fakeClaudeEnrollmentStore: &fakeClaudeEnrollmentStore{leaser: fx.leaser}}
	fx.rt.seedHome(agyTestVolume, nil)
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	fx.cfg = AntigravityEnrollmentConfig{
		AuthIdentityID: "agy-main", EnrollmentID: "agy-main/antigravity_cli",
		Route: "google_antigravity", CostOwner: "operator", AccountBinding: "operator@example.test",
		Volume: agyTestVolume, Runtime: fx.rt, AgentImage: agyTestImage,
		Terminal: AntigravityTerminal{Stdin: strings.NewReader("4/0Afixture-code\n"), Stdout: &fx.stdout, Stderr: &fx.stderr},
		Store:    fx.store, AuthStoreLeaser: fx.leaser,
		Now:    func() time.Time { return base },
		config: agyTestConfig(),
	}
	return fx
}

func (fx *agyEnrollFixture) enroll(t *testing.T) (AntigravityEnrollmentResult, error) {
	t.Helper()
	return EnrollAntigravity(t.Context(), fx.cfg)
}

// fakeAgyEnrollmentStore is the Claude enrollment fake with the
// Antigravity append, which keeps the approval each generation was given.
type fakeAgyEnrollmentStore struct {
	*fakeClaudeEnrollmentStore
	approvals [][]domain.AntigravityCallKind
}

func (s *fakeAgyEnrollmentStore) AppendSignedInGeneration(
	ctx context.Context, generation domain.EnrollmentGeneration, kinds []domain.AntigravityCallKind, now time.Time,
) (domain.EnrollmentGeneration, error) {
	stamped, err := s.AppendGeneration(ctx, generation, now)
	if err == nil {
		s.approvals = append(s.approvals, kinds)
	}
	return stamped, err
}

// fakeAgyReSignInStore holds one enrollment with its current generation and
// the approval each generation was given; BeginReSignIn ends the live one.
type fakeAgyReSignInStore struct {
	leaser      *fakeLeaser
	enrollment  domain.ClientEnrollment
	generations []domain.EnrollmentGeneration
	approvals   [][]domain.AntigravityCallKind
	ended       bool
	appendErr   error
}

func (s *fakeAgyReSignInStore) BeginReSignIn(
	_ context.Context, id domain.ClientEnrollmentID, holder domain.InvocationID, now, expiresAt time.Time,
) (domain.AuthStoreMutationLease, domain.ClientEnrollment, domain.EnrollmentGeneration, error) {
	if id != s.enrollment.ID {
		return domain.AuthStoreMutationLease{}, domain.ClientEnrollment{}, domain.EnrollmentGeneration{},
			errors.New("no such enrollment")
	}
	current := s.generations[len(s.generations)-1]
	s.leaser.lease = domain.AuthStoreMutationLease{
		AuthIdentityID: s.enrollment.AuthIdentityID, Holder: holder, Fence: 9, AcquiredAt: now, ExpiresAt: expiresAt,
		GenerationBinding: &domain.LeaseGenerationBinding{
			EnrollmentID: id, AuthStoreVolume: current.AuthStoreVolume, Generation: current.Ordinal,
		},
	}
	s.ended = true
	return s.leaser.lease, s.enrollment, current, nil
}

func (s *fakeAgyReSignInStore) AppendSignedInGeneration(
	_ context.Context, generation domain.EnrollmentGeneration, kinds []domain.AntigravityCallKind, _ time.Time,
) (domain.EnrollmentGeneration, error) {
	if s.appendErr != nil {
		return domain.EnrollmentGeneration{}, s.appendErr
	}
	generation.Ordinal = len(s.generations) + 1
	s.generations = append(s.generations, generation)
	s.approvals = append(s.approvals, kinds)
	return generation, nil
}

func newAgyReSignIn(t *testing.T, rt *agyStandIn) (AntigravityReSignInConfig, *fakeAgyReSignInStore, *fakeLeaser) {
	t.Helper()
	leaser := &fakeLeaser{}
	store := &fakeAgyReSignInStore{
		leaser:     leaser,
		enrollment: antigravityEnrollment("agy-main/antigravity_cli", "agy-main", "google_antigravity", "operator@example.test"),
		generations: []domain.EnrollmentGeneration{{
			EnrollmentID: "agy-main/antigravity_cli", Ordinal: 1, AuthStoreVolume: agyTestVolume,
			AccountBinding: "operator@example.test",
		}},
		approvals: [][]domain.AntigravityCallKind{{domain.AntigravityCallReview}},
	}
	if _, ok := rt.vols[agyTestVolume]; !ok {
		if err := rt.CreateVolume(t.Context(), agyTestVolume, antigravityHomeVolumeSizeMB, nil); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	return AntigravityReSignInConfig{
		EnrollmentID: "agy-main/antigravity_cli", AccountBinding: "operator@example.test",
		Runtime: rt, AgentImage: agyTestImage,
		Terminal: AntigravityTerminal{Stdin: strings.NewReader("4/0Afixture-code\n"), Stdout: io.Discard},
		Store:    store, AuthStoreLeaser: leaser,
		Now:    func() time.Time { return base },
		config: agyTestConfig(),
	}, store, leaser
}

func assertNoAgyMarker(t *testing.T, where string, value any) {
	t.Helper()
	if text := fmt.Sprintf("%+v", value); strings.Contains(text, agyTestMarker) {
		t.Errorf("the home's bytes reached %s: %s", where, text)
	}
}

// TestAntigravityHomeBytesReachNoFreesideSurface runs every path that touches
// a home over one whose files carry the marker and whose guests print them,
// and asserts the marker reaches no result, error, store record, or the
// operator's streams apart from what the sign-in CLI itself prints there.
func TestAntigravityHomeBytesReachNoFreesideSurface(t *testing.T) {
	t.Parallel()
	fx := newAgyEnrollFixture(t)
	result, err := fx.enroll(t)
	if err != nil {
		t.Fatalf("enroll = %v", err)
	}
	if result.Tier != "Google AI Pro" || result.Generation != 1 {
		t.Errorf("enroll result = %+v, want generation 1 with the tier", result)
	}
	assertNoAgyMarker(t, "the enrollment result", result)
	assertNoAgyMarker(t, "the recorded identity", fx.store.identity)
	assertNoAgyMarker(t, "the recorded bootstrap", fx.store.bootstrap)
	assertNoAgyMarker(t, "the recorded generations", fx.store.generations)
	assertNoAgyMarker(t, "the operator's stdout", fx.stdout.String())
	assertNoAgyMarker(t, "the operator's stderr", fx.stderr.String())
	if g := fx.store.generations[0]; g.StoreManifestDigest != nil || g.TokenExpiry != nil {
		t.Errorf("generation one = %+v, want no digest and no expiry", g)
	}

	cfg, store, _ := newAgyReSignIn(t, fx.rt)
	again, err := ReSignInAntigravity(t.Context(), cfg)
	if err != nil {
		t.Fatalf("re-sign-in = %v", err)
	}
	assertNoAgyMarker(t, "the re-sign-in result", again)
	assertNoAgyMarker(t, "the re-sign-in generations", store.generations)

	// A signed-out home: every answer the guests give carries the marker.
	signedOut := newAgyStandIn(t)
	signedOut.seedHome(agyTestVolume, nil)
	answer, err := CheckAntigravitySignIn(t.Context(), agyTestHome(signedOut))
	if err != nil || answer != AntigravitySignedOut {
		t.Fatalf("check of a signed-out home = %q, %v", answer, err)
	}
	tier, err := ReadAntigravityTier(t.Context(), agyTestHome(signedOut))
	if !errors.Is(err, ErrAntigravitySignedOut) || tier != "" {
		t.Fatalf("tier of a signed-out home = %q, %v; want ErrAntigravitySignedOut", tier, err)
	}
	assertNoAgyMarker(t, "the tier error", err)
	signedOut.guests[wardname.AgyCheck] = func(
		_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer,
	) (int, error) {
		echoHome(home, stdout)
		return 2, nil
	}
	if _, err := CheckAntigravitySignIn(t.Context(), agyTestHome(signedOut)); !errors.Is(err, ErrAntigravityCheckInconclusive) {
		t.Fatalf("inconclusive check = %v", err)
	} else {
		assertNoAgyMarker(t, "the inconclusive check's error", err)
	}

	for _, stdoutEchoes := range []bool{false, true} {
		models := newAgyModelsFixture(t, func(
			_ context.Context, home map[string][]byte, _ io.Reader, stdout, stderr io.Writer,
		) (int, error) {
			_, _ = io.WriteString(stdout, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t)))
			if stdoutEchoes {
				echoHome(home, stdout)
			}
			echoHome(home, stderr)
			return 0, nil
		})
		report, err := models.discover(t)
		if stdoutEchoes == (err == nil) {
			t.Fatalf("model list with the home echoed on stdout %t = %v", stdoutEchoes, err)
		}
		assertNoAgyMarker(t, "the model list", report)
		assertNoAgyMarker(t, "the model list's error", err)
	}

	// Adoption runs no guest at all.
	adoptRT := newAgyStandIn(t)
	if err := adoptRT.CreateVolume(t.Context(), agyTestVolume, antigravityHomeVolumeSizeMB, nil); err != nil {
		t.Fatal(err)
	}
	adoptLeaser := &fakeLeaser{}
	adopted, err := AdoptAntigravityAuth(t.Context(), AntigravityAuthAdoptionConfig{
		AuthAdoptionConfig: AuthAdoptionConfig{
			Identity: domain.AuthIdentity{
				ID: "agy-main", Provider: domain.AuthProviderGoogle, AuthStoreMutationLease: true,
				Enabled: true, CostOwner: "operator",
			},
			EnrollmentID: "agy-main/antigravity_cli", Route: "google_antigravity", CostOwner: "operator",
			Store:           &fakeAdoptionStore{fakeClaudeEnrollmentStore: fakeClaudeEnrollmentStore{leaser: adoptLeaser}},
			AuthStoreLeaser: adoptLeaser,
		},
		AccountBinding: "operator@example.test", Volume: agyTestVolume, Runtime: adoptRT,
	})
	if err != nil {
		t.Fatalf("adopt = %v", err)
	}
	if len(adoptRT.specs) != 0 || len(adoptRT.roles) != 0 {
		t.Errorf("adoption ran guests: %v", adoptRT.roles)
	}
	if adopted.Generation.StoreManifestDigest != nil || adopted.Generation.TokenExpiry != nil {
		t.Errorf("adopted generation = %+v, want no digest and no expiry", adopted.Generation)
	}
	assertNoAgyMarker(t, "the adoption result", adopted)
}

// TestAntigravityGuestsMountTheHomeWritableOnlyToSignIn pins each guest's
// shape from what an enrollment created.
func TestAntigravityGuestsMountTheHomeWritableOnlyToSignIn(t *testing.T) {
	t.Parallel()
	fx := newAgyEnrollFixture(t)
	if _, err := fx.enroll(t); err != nil {
		t.Fatal(err)
	}
	wantRoles := []string{wardname.AgySignIn, wardname.AgyTrust, wardname.AgyCheck, wardname.AgyTier}
	if !slices.Equal(fx.rt.roles, wantRoles) {
		t.Fatalf("guests ran %v, want %v", fx.rt.roles, wantRoles)
	}
	for _, spec := range fx.rt.specs {
		role := strings.TrimPrefix(spec.Name, wardname.AntigravityGuestPrefix)[13:]
		signIn := role == wardname.AgySignIn
		if len(spec.Mounts) != 1 || spec.Mounts[0].Source != agyTestVolume ||
			spec.Mounts[0].Target != antigravityHomeTarget || spec.Mounts[0].ReadOnly == signIn {
			t.Errorf("%s mounts %+v; only the sign-in guest mounts the home writable", role, spec.Mounts)
		}
		if spec.Terminal != signIn {
			t.Errorf("%s terminal = %v; only the sign-in guest has one", role, spec.Terminal)
		}
		if networkless := role == wardname.AgyTrust; spec.NetworkDisabled != networkless {
			t.Errorf("%s network disabled = %v; only the trust guest is networkless", role, spec.NetworkDisabled)
		}
		if !slices.Contains(spec.Env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") || !slices.Contains(spec.Env, "HOME=/root") {
			t.Errorf("%s environment = %v", role, spec.Env)
		}
	}
	if len(fx.rt.ctrs) != 0 || len(fx.rt.nets) != 0 {
		t.Errorf("enrollment left %d container(s) and %d network(s)", len(fx.rt.ctrs), len(fx.rt.nets))
	}
}

// TestEnrollAntigravityDeletesTheHomeOnFailure: whichever step fails after
// the volume exists, the volume goes, no generation is appended, and the
// lease is released.
func TestEnrollAntigravityDeletesTheHomeOnFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		arrange func(fx *agyEnrollFixture)
		want    error
	}{
		"no code pasted": {
			arrange: func(fx *agyEnrollFixture) { fx.cfg.Terminal.Stdin = strings.NewReader("") },
			want:    ErrAntigravitySignInIncomplete,
		},
		"trusted workspace": {
			arrange: func(fx *agyEnrollFixture) {
				fx.rt.seedHome(agyTestVolume, map[string][]byte{agySettings: []byte(`{"trustedWorkspaces":[]}`)})
			},
			want: ErrAntigravityTrustedWorkspace,
		},
		"inconclusive trust": {
			arrange: func(fx *agyEnrollFixture) { fx.rt.guests[wardname.AgyTrust] = agyStatus(64) },
			want:    ErrAntigravityCheckInconclusive,
		},
		"inconclusive check": {
			arrange: func(fx *agyEnrollFixture) { fx.rt.guests[wardname.AgyCheck] = agyStatus(64) },
			want:    ErrAntigravityCheckInconclusive,
		},
		"append fails": {
			arrange: func(fx *agyEnrollFixture) { fx.store.appendErr = errors.New("store unavailable") },
		},
		"home in use": {
			arrange: func(fx *agyEnrollFixture) {
				fx.rt.onCreateVolume = func(string) error {
					fx.rt.ctrs["review-run"] = &fakeCtr{spec: ContainerSpec{
						Name: "review-run", Mounts: []Mount{{Type: MountVolume, Source: agyTestVolume, Target: "/root", ReadOnly: true}},
					}}
					fx.rt.onCreateVolume = nil
					return nil
				}
			},
			want: ErrAntigravityHomeInUse,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAgyEnrollFixture(t)
			tc.arrange(fx)
			_, err := fx.enroll(t)
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("enroll = %v, want %v", err, tc.want)
			}
			if _, ok := fx.rt.vols[agyTestVolume]; ok {
				t.Error("a failed enrollment left the home volume")
			}
			if len(fx.store.generations) != 0 || !fx.leaser.released {
				t.Errorf("failed enrollment: %d generation(s), lease released %v", len(fx.store.generations), fx.leaser.released)
			}
			for id := range fx.rt.ctrs {
				if strings.HasPrefix(id, wardname.AntigravityGuestPrefix) {
					t.Errorf("failed enrollment left guest %s", id)
				}
			}
		})
	}
}

// TestEnrollAntigravityRecordsATierItCannotRead: the tier is display text,
// so an unreadable one leaves the tier empty and the enrollment stands.
func TestEnrollAntigravityRecordsATierItCannotRead(t *testing.T) {
	t.Parallel()
	for name, tier := range map[string]string{
		"control character": "Pro\x1b[2J",
		"empty":             "",
		"too long":          strings.Repeat("P", antigravityTierNameCap+1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fx := newAgyEnrollFixture(t)
			fx.rt.guests[wardname.AgyTier] = agyTier(tier)
			result, err := fx.enroll(t)
			if err != nil || result.Tier != "" || len(fx.store.generations) != 1 {
				t.Fatalf("enroll = %+v, %v; want generation one with no tier", result, err)
			}
		})
	}
}

// TestEnrollAntigravityFailsOnALeftBehindTierGuest: a tier guest teardown
// can't prove gone may still mount the home, so the tier read's tolerance
// stops there and enrollment fails with the removal instructions.
func TestEnrollAntigravityFailsOnALeftBehindTierGuest(t *testing.T) {
	t.Parallel()
	fx := newAgyEnrollFixture(t)
	fx.rt.onDeleteContainer = func(id string) (bool, error) {
		return strings.HasSuffix(id, "-"+string(wardname.AgyTier)), nil
	}
	_, err := fx.enroll(t)
	var leftBehind guestLeftBehindError
	if !errors.As(err, &leftBehind) || !strings.Contains(err.Error(), "container delete --force") {
		t.Fatalf("enroll = %v, want the left-behind tier guest", err)
	}
	if len(fx.store.generations) != 0 {
		t.Fatalf("recorded %d generation(s) with a guest left behind", len(fx.store.generations))
	}
}

// TestEnrollAntigravityCallApproval: enrollment records the approval the
// owner gave with generation one, and a malformed one refuses before
// anything is recorded or any guest starts.
func TestEnrollAntigravityCallApproval(t *testing.T) {
	t.Parallel()
	t.Run("records the approval with the generation", func(t *testing.T) {
		t.Parallel()
		fx := newAgyEnrollFixture(t)
		fx.cfg.CallApproval = []domain.AntigravityCallKind{domain.AntigravityCallReview, domain.AntigravityCallProofLaunch}
		if _, err := fx.enroll(t); err != nil {
			t.Fatalf("enroll = %v", err)
		}
		if len(fx.store.approvals) != 1 || !slices.Equal(fx.store.approvals[0], fx.cfg.CallApproval) {
			t.Fatalf("recorded approvals %v, want [%v]", fx.store.approvals, fx.cfg.CallApproval)
		}
	})
	// The domain owns the approval's refusals; one case shows the flow
	// applies them before it begins or starts any guest.
	t.Run("refuses a malformed approval first", func(t *testing.T) {
		t.Parallel()
		fx := newAgyEnrollFixture(t)
		fx.cfg.CallApproval = []domain.AntigravityCallKind{"writer"}
		if _, err := fx.enroll(t); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("enroll with a writer kind = %v, want ErrAntigravityCallKindUnknown", err)
		}
		if len(fx.rt.specs) != 0 || fx.store.identity.ID != "" || len(fx.store.generations) != 0 {
			t.Errorf("refused enrollment ran %d guest(s), began %q, recorded %d generation(s)",
				len(fx.rt.specs), fx.store.identity.ID, len(fx.store.generations))
		}
	})
}

func TestReSignInAntigravity(t *testing.T) {
	t.Parallel()
	t.Run("appends the next generation on the same home", func(t *testing.T) {
		t.Parallel()
		rt := newAgyStandIn(t)
		rt.seedHome(agyTestVolume, nil)
		cfg, store, leaser := newAgyReSignIn(t, rt)
		cfg.CallApproval = []domain.AntigravityCallKind{domain.AntigravityCallModelList}
		result, err := ReSignInAntigravity(t.Context(), cfg)
		if err != nil || result.Generation != 2 || result.AuthStoreVolume != agyTestVolume || !leaser.released {
			t.Fatalf("re-sign-in = %+v, %v (released %v)", result, err, leaser.released)
		}
		if g := store.generations[1]; g.AuthStoreVolume != agyTestVolume || g.LeaseFence != 9 || g.StoreManifestDigest != nil {
			t.Errorf("generation two = %+v", g)
		}
		if !store.ended || !slices.Equal(store.approvals[1], cfg.CallApproval) {
			t.Errorf("re-sign-in ended the old approval %v and recorded %v; want true and %v",
				store.ended, store.approvals[1], cfg.CallApproval)
		}
	})
	t.Run("an unknown call kind refuses before the lease or any guest", func(t *testing.T) {
		t.Parallel()
		rt := newAgyStandIn(t)
		rt.seedHome(agyTestVolume, nil)
		cfg, store, _ := newAgyReSignIn(t, rt)
		cfg.CallApproval = []domain.AntigravityCallKind{domain.AntigravityCallReview, "writer"}
		if _, err := ReSignInAntigravity(t.Context(), cfg); !errors.Is(err, domain.ErrAntigravityCallKindUnknown) {
			t.Fatalf("re-sign-in = %v, want ErrAntigravityCallKindUnknown", err)
		}
		if len(rt.specs) != 0 || store.ended || len(store.generations) != 1 {
			t.Errorf("refused re-sign-in ran %d guest(s), ended the approval %v, left %d generation(s)",
				len(rt.specs), store.ended, len(store.generations))
		}
	})
	t.Run("a running review on the home refuses", func(t *testing.T) {
		t.Parallel()
		rt := newAgyStandIn(t)
		rt.seedHome(agyTestVolume, nil)
		rt.ctrs["review-run"] = &fakeCtr{started: true, spec: ContainerSpec{
			Name: "review-run", Mounts: []Mount{{Type: MountVolume, Source: agyTestVolume, Target: claudeReviewHome, ReadOnly: true}},
		}}
		cfg, store, leaser := newAgyReSignIn(t, rt)
		cfg.CallApproval = []domain.AntigravityCallKind{domain.AntigravityCallReview}
		if _, err := ReSignInAntigravity(t.Context(), cfg); !errors.Is(err, ErrAntigravityHomeInUse) {
			t.Fatalf("re-sign-in = %v, want ErrAntigravityHomeInUse", err)
		}
		if len(rt.roles) != 0 || len(store.generations) != 1 || !leaser.released {
			t.Errorf("refused re-sign-in ran %v, left %d generation(s), lease released %v",
				rt.roles, len(store.generations), leaser.released)
		}
	})
	t.Run("a failed sign-in keeps the previous generation and the home", func(t *testing.T) {
		t.Parallel()
		rt := newAgyStandIn(t)
		rt.seedHome(agyTestVolume, nil)
		cfg, store, leaser := newAgyReSignIn(t, rt)
		cfg.Terminal.Stdin = strings.NewReader("")
		if _, err := ReSignInAntigravity(t.Context(), cfg); !errors.Is(err, ErrAntigravitySignInIncomplete) {
			t.Fatalf("re-sign-in = %v, want ErrAntigravitySignInIncomplete", err)
		}
		if len(store.generations) != 1 || !leaser.released {
			t.Errorf("failed re-sign-in: %d generation(s), lease released %v", len(store.generations), leaser.released)
		}
		if _, ok := rt.vols[agyTestVolume]; !ok {
			t.Error("a failed re-sign-in deleted the home volume")
		}
	})
	t.Run("another account refuses before any guest", func(t *testing.T) {
		t.Parallel()
		rt := newAgyStandIn(t)
		cfg, store, leaser := newAgyReSignIn(t, rt)
		cfg.AccountBinding = "someone-else@example.test"
		if _, err := ReSignInAntigravity(t.Context(), cfg); !errors.Is(err, domain.ErrAccountBindingMismatch) {
			t.Fatalf("re-sign-in = %v, want ErrAccountBindingMismatch", err)
		}
		if len(rt.specs) != 0 || len(store.generations) != 1 || !leaser.released {
			t.Errorf("refused re-sign-in ran %d guest(s), left %d generation(s), released %v",
				len(rt.specs), len(store.generations), leaser.released)
		}
	})
}

// TestAntigravityGuestTimesOut: a guest that never exits is ended by its own
// deadline and torn down. The deadline is real time, so it runs in a bubble.
func TestAntigravityGuestTimesOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rt := newAgyStandIn(t)
		rt.seedHome(agyTestVolume, nil)
		rt.guests[wardname.AgyTrust] = agyHang
		start := time.Now()
		err := CheckAntigravityTrust(context.Background(), agyTestHome(rt))
		var failure *ConformanceFailure
		if !errors.As(err, &failure) || !errors.Is(failure.Err, context.DeadlineExceeded) {
			t.Fatalf("trust check = %v, want the guest's deadline", err)
		}
		if elapsed := time.Since(start); elapsed != antigravityGuestTimeout {
			t.Errorf("the guest ran %v, want its %v deadline", elapsed, antigravityGuestTimeout)
		}
		if len(rt.ctrs) != 0 {
			t.Errorf("a timed-out guest was left: %d container(s)", len(rt.ctrs))
		}
	})
}

func TestJudgeAntigravitySignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		output string
		want   AntigravitySignIn
	}{
		{0, "", AntigravitySignedIn},
		{1, "Error: Please sign in first.", AntigravitySignedOut},
		{1, "network unreachable", ""},
		{64, "Please sign in", ""},
		{2, "", ""},
	} {
		if got := judgeAntigravitySignIn(tc.status, []byte(tc.output)); got != tc.want {
			t.Errorf("judge(%d, %q) = %q, want %q", tc.status, tc.output, got, tc.want)
		}
	}
}

func TestValidateHomeVolumeNameRefusesRigNamespaces(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "-home", "home,volume", "freeside-handoff-conf-0123456789abcdef-ws"} {
		if err := validateHomeVolumeName(name); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("validateHomeVolumeName(%q) = %v, want ErrInvalidConfig", name, err)
		}
	}
	if err := validateHomeVolumeName(agyTestVolume); err != nil {
		t.Errorf("validateHomeVolumeName(%q) = %v", agyTestVolume, err)
	}
}

// fakeAdoptionStore is an AuthAdoptionStore with no prior enrollment.
type fakeAdoptionStore struct {
	fakeClaudeEnrollmentStore
}

func (*fakeAdoptionStore) Enrolled(
	context.Context, domain.AuthIdentityID, domain.HarnessClientKind,
) (domain.ClientEnrollment, domain.EnrollmentGeneration, bool, error) {
	return domain.ClientEnrollment{}, domain.EnrollmentGeneration{}, false, nil
}
