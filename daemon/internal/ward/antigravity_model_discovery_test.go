package ward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const agyModelsTestVersion = "agy 1.24.3"

func agyModelsSpikeList(t *testing.T) string {
	t.Helper()
	list, err := os.ReadFile("testdata/agy-models-i2.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(list)
}

func agyModelsAnswer(version, list string) string {
	return version + "\n" + antigravityModelsMarker + "\n" + list
}

func agyModels(status int, stdout string) agyGuestPlay {
	return func(_ context.Context, home map[string][]byte, _ io.Reader, out, errOut io.Writer) (int, error) {
		echoHome(home, errOut)
		_, _ = io.WriteString(out, stdout)
		return status, nil
	}
}

type agyModelsFixture struct {
	rt        *agyStandIn
	gate      *fakeCLIHeldGate
	discovery AntigravityModelDiscovery
	bound     []RuntimeResourceNames
	released  []RuntimeResourceNames

	mu sync.Mutex
	at time.Time
}

func newAgyModelsFixture(t *testing.T, models agyGuestPlay) *agyModelsFixture {
	t.Helper()
	fx := &agyModelsFixture{
		rt: newAgyStandIn(t), gate: &fakeCLIHeldGate{fakeLeaser: &fakeLeaser{}},
		at: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC),
	}
	fx.rt.seedHome(agyTestVolume, map[string][]byte{agySignInFile: []byte(agyTestMarker + "-token")})
	fx.rt.guests[wardname.AgySettings] = agyStatus(0)
	fx.rt.guests[wardname.AgyModels] = models
	fx.discovery = AntigravityModelDiscovery{
		Runtime: fx.rt, Image: agyTestImage, Gate: fx.gate,
		Authorize: func(_ context.Context, names RuntimeResourceNames) error {
			fx.bound = append(fx.bound, names)
			return nil
		},
		Release: func(_ context.Context, names RuntimeResourceNames) error {
			fx.released = append(fx.released, names)
			return nil
		},
		Now:    fx.now,
		config: agyTestConfig(),
	}
	return fx
}

func (fx *agyModelsFixture) now() time.Time {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.at
}

func (fx *agyModelsFixture) advance(d time.Duration) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	fx.at = fx.at.Add(d)
}

func (fx *agyModelsFixture) discover(t *testing.T) (ModelReport, error) {
	t.Helper()
	report, err := fx.discovery.Discover(t.Context(), testCLIHeldHome, testCLIHeldIdentity)
	fx.rt.mu.Lock()
	left := len(fx.rt.ctrs) + len(fx.rt.nets)
	fx.rt.mu.Unlock()
	if left != 0 {
		t.Errorf("left %d containers and networks behind", left)
	}
	if live := fx.gate.liveReadHolds(); live != 0 {
		t.Errorf("left %d read holds live", live)
	}
	return report, err
}

func refuseModelsWithFixedText(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("discovery succeeded, want a refusal")
	}
	for _, leak := range []string{agyTestMarker, "Please sign in", "gemini", "Gemini", "claude", "garbage", agyModelsTestVersion} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q carries the CLI's text %q", err, leak)
		}
	}
}

func TestAntigravityModelDiscoveryKeepsOnlyGoogleModelsWithTheEffortTheirIDsCarry(t *testing.T) {
	t.Parallel()
	report, err := newAgyModelsFixture(t, agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t)))).discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if report.CLIBuild != agyModelsTestVersion {
		t.Errorf("CLI build = %q, want %q", report.CLIBuild, agyModelsTestVersion)
	}
	want := map[string]struct {
		name    string
		efforts []string
	}{
		"gemini-4-neon-high":            {"Gemini 4 Neon (High)", []string{"high"}},
		"gemini-4-neon-xhigh":           {"Gemini 4 Neon (XHigh)", []string{"xhigh"}},
		"gemini-4-neon-medium":          {"Gemini 4 Neon (Medium)", []string{"medium"}},
		"gemini-4-neon-low":             {"Gemini 4 Neon (Low)", []string{"low"}},
		"gemini-4-carbon-medium":        {"Gemini 4 Carbon (Medium)", []string{"medium"}},
		"gemini-4-carbon-high":          {"Gemini 4 Carbon (High)", []string{"high"}},
		"gemini-4-carbon-low":           {"Gemini 4 Carbon (Low)", []string{"low"}},
		"gemini-4-hydrogen-high":        {"Gemini 4 Hydrogen (High)", []string{"high"}},
		"gemini-4-hydrogen-xhigh":       {"Gemini 4 Hydrogen (XHigh)", []string{"xhigh"}},
		"gemini-4-hydrogen-medium":      {"Gemini 4 Hydrogen (Medium)", []string{"medium"}},
		"gemini-4-hydrogen-low":         {"Gemini 4 Hydrogen (Low)", []string{"low"}},
		"gemini-pro-orchestrator-neon":  {"Orchestrator (Neon)", []string{}},
		"gemini-pro-orchestrator":       {"Orchestrator (Carbon)", []string{}},
		"gemini-pro-orchestrator-argon": {"Orchestrator (Argon)", []string{}},
	}
	if len(report.Models) != len(want) {
		t.Fatalf("kept %d models, want the %d Google ones: %+v", len(report.Models), len(want), report.Models)
	}
	for _, model := range report.Models {
		w, ok := want[model.ID]
		switch {
		case !ok:
			t.Errorf("kept %q, which is not one of Google's models", model.ID)
		case model.DisplayName != w.name || !slices.Equal(model.EffortLevels, w.efforts) || model.EffortLevels == nil:
			t.Errorf("%s = %+v, want name %q and efforts %v", model.ID, model, w.name, w.efforts)
		case model.ResolvedModel != nil:
			t.Errorf("%s resolves to %q, want no resolved model", model.ID, *model.ResolvedModel)
		}
	}
	if _, err := report.Catalog("agy-enrollment", time.Now()); err != nil {
		t.Errorf("the report does not form a catalog: %v", err)
	}
}

func TestAntigravityModelDiscoveryRunsAgyModelsOnTheHomeReadOnly(t *testing.T) {
	t.Parallel()
	fx := newAgyModelsFixture(t, agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t))))
	before := fx.rt.home(agyTestVolume)
	report, err := fx.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	for _, model := range report.Models {
		if strings.Contains(fmt.Sprint(model), agyTestMarker) {
			t.Errorf("model %+v carries the home's bytes", model)
		}
	}
	var models []ContainerSpec
	for _, spec := range fx.rt.specs {
		if len(spec.Mounts) != 1 || !spec.Mounts[0].ReadOnly || spec.Mounts[0].Source != agyTestVolume {
			t.Errorf("guest %s mounts %+v, want the home alone, read-only", spec.Name, spec.Mounts)
		}
		if strings.HasSuffix(spec.Name, "-"+wardname.AgyModels) {
			models = append(models, spec)
		}
	}
	if len(models) != 1 || !slices.Equal(models[0].Command, []string{"/bin/sh", "-c", antigravityModelsScript}) {
		t.Fatalf("model guests = %+v, want one running the models script", models)
	}
	if !strings.Contains(antigravityModelsScript, antigravityBinary+" models") ||
		strings.Contains(antigravityModelsScript, "acp") || strings.Contains(antigravityModelsScript, " -p") {
		t.Errorf("models script %q, want agy --version and agy models and nothing that reaches a model", antigravityModelsScript)
	}
	if !slices.Equal(fx.gate.kinds, []domain.AntigravityCallKind{domain.AntigravityCallModelList}) {
		t.Errorf("gate call kinds = %v, want model_list", fx.gate.kinds)
	}
	if after := fx.rt.home(agyTestVolume); !maps.EqualFunc(before, after, slices.Equal) {
		t.Errorf("the home changed: %v, want %v", after, before)
	}
}

func TestAntigravityModelDiscoveryBindsItsGuestsToTheRigAndReleasesThem(t *testing.T) {
	t.Parallel()
	fx := newAgyModelsFixture(t, agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t))))
	if _, err := fx.discover(t); err != nil {
		t.Fatalf("Discover: %v", err)
	}
	var bound []string
	for _, names := range fx.bound {
		bound = append(bound, names.Containers...)
	}
	if len(bound) != len(fx.rt.specs) {
		t.Fatalf("bound %v, want every created guest", bound)
	}
	for _, spec := range fx.rt.specs {
		if !slices.Contains(bound, spec.Name) {
			t.Errorf("guest %s was created without being bound to the rig", spec.Name)
		}
	}
	if !slices.EqualFunc(fx.bound, fx.released, func(a, b RuntimeResourceNames) bool {
		return slices.Equal(a.Containers, b.Containers) && slices.Equal(a.Networks, b.Networks)
	}) {
		t.Errorf("released %v, want every bound guest %v", fx.released, fx.bound)
	}
}

func TestAntigravityModelDiscoveryNeedsAModelListApproval(t *testing.T) {
	t.Parallel()
	fx := newAgyModelsFixture(t, agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t))))
	fx.gate.refuse = fmt.Errorf("antigravity model_list call: %w", domain.ErrAntigravityCallNotApproved)
	_, err := fx.discover(t)
	if !errors.Is(err, ErrAntigravityModelListNotApproved) || !errors.Is(err, domain.ErrAntigravityCallNotApproved) {
		t.Fatalf("Discover = %v, want %v", err, ErrAntigravityModelListNotApproved)
	}
	if len(fx.rt.specs) != 0 {
		t.Errorf("created %d guests, want none", len(fx.rt.specs))
	}
}

func TestAntigravityModelDiscoverySignedOutNamesReEnroll(t *testing.T) {
	t.Parallel()
	signedOut := func(_ context.Context, home map[string][]byte, _ io.Reader, stdout, _ io.Writer) (int, error) {
		echoHome(home, stdout)
		_, _ = fmt.Fprintln(stdout, agyModelsTestVersion)
		_, _ = fmt.Fprintln(stdout, antigravityModelsMarker)
		_, _ = fmt.Fprintln(stdout, "Please sign in to use Antigravity.")
		return 1, nil
	}
	fx := newAgyModelsFixture(t, signedOut)
	_, err := fx.discover(t)
	refuseModelsWithFixedText(t, err)
	if !slices.Equal(fx.gate.lapsed, []ReviewHome{testCLIHeldHome}) {
		t.Errorf("lapses recorded = %+v, want one on the home it read", fx.gate.lapsed)
	}
	if !errors.Is(err, ErrAntigravitySignedOut) || !strings.Contains(err.Error(), "freesided auth re-enroll") {
		t.Fatalf("Discover = %v, want %v naming freesided auth re-enroll", err, ErrAntigravitySignedOut)
	}
}

func TestAntigravityModelDiscoveryRefusesBadOutputWithoutQuotingIt(t *testing.T) {
	t.Parallel()
	list := agyModelsSpikeList(t)
	for name, tc := range map[string]struct {
		play agyGuestPlay
		want error
	}{
		"garbage":      {agyModels(0, "garbage "+agyTestMarker), ErrModelReportMalformed},
		"no list":      {agyModels(0, agyModelsTestVersion+"\n"+list), ErrModelReportMalformed},
		"no version":   {agyModels(0, agyModelsAnswer("", list)), ErrModelReportMalformed},
		"another exit": {agyModels(2, agyModelsAnswer(agyModelsTestVersion, list)), ErrModelReportRefused},
		"no tab":       {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini-4-neon-high Gemini\n")), ErrModelReportMalformed},
		"no name":      {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini-4-neon-high\t\n")), ErrModelReportMalformed},
		"an option":    {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "-gemini-4\tGemini\n")), ErrModelReportMalformed},
		"a spaced id":  {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini 4\tGemini\n")), ErrModelReportMalformed},
		"a second tab": {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini-4\tGemini\tPro\n")), ErrModelReportMalformed},
		"a control":    {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini-4\tGemini\r\n")), ErrModelReportMalformed},
		"not UTF-8":    {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "gemini-4\tGemini \xff\n")), ErrModelReportMalformed},
		"a duplicate":  {agyModels(0, agyModelsAnswer(agyModelsTestVersion, list+"gemini-4-neon-low\tGemini 4 Neon (Low)\n")), ErrModelReportMalformed},
		"another vendor's duplicate": {
			agyModels(0, agyModelsAnswer(agyModelsTestVersion, list+"claude-opus-5-5-low\tClaude Opus 5.5 (Low)\n")),
			ErrModelReportMalformed,
		},
		"no Google model": {
			agyModels(0, agyModelsAnswer(agyModelsTestVersion, "claude-opus-5-5-high\tClaude Opus 5.5 (High)\n")),
			domain.ErrNoDiscoveredModels,
		},
		"an empty list": {agyModels(0, agyModelsAnswer(agyModelsTestVersion, "")), domain.ErrNoDiscoveredModels},
		"too long": {
			agyModels(0, agyModelsAnswer(agyModelsTestVersion, strings.Repeat("gemini-x\tGemini\n", antigravityOutputCap))),
			ErrModelReportMalformed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			report, err := newAgyModelsFixture(t, tc.play).discover(t)
			refuseModelsWithFixedText(t, err)
			if !errors.Is(err, tc.want) || len(report.Models) != 0 {
				t.Fatalf("Discover = %+v, %v; want no models and %v", report, err, tc.want)
			}
		})
	}
}

func TestAntigravityModelDiscoveryDiscardsAListAfterItsHoldEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		during func(fx *agyModelsFixture)
		want   error
	}{
		"window ended":     {func(fx *agyModelsFixture) { fx.advance(antigravityModelsHoldWindow) }, ErrLeaseWindowEnded},
		"generation moved": {func(fx *agyModelsFixture) { fx.gate.withdrawn = ErrCLIHeldHomeMoved }, ErrCLIHeldHomeMoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var fx *agyModelsFixture
			answer := agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t)))
			fx = newAgyModelsFixture(t, func(
				ctx context.Context, home map[string][]byte, stdin io.Reader, stdout, stderr io.Writer,
			) (int, error) {
				tc.during(fx)
				return answer(ctx, home, stdin, stdout, stderr)
			})
			report, err := fx.discover(t)
			if !errors.Is(err, tc.want) || len(report.Models) != 0 {
				t.Fatalf("Discover = %+v, %v; want no models and %v", report, err, tc.want)
			}
		})
	}
}

func TestAntigravityModelDiscoveryRefusesAHomeMountedWritable(t *testing.T) {
	t.Parallel()
	fx := newAgyModelsFixture(t, agyModels(0, agyModelsAnswer(agyModelsTestVersion, agyModelsSpikeList(t))))
	fx.rt.mu.Lock()
	fx.rt.ctrs["someone-else"] = &fakeCtr{started: true, spec: ContainerSpec{
		Mounts: []Mount{{Type: MountVolume, Source: agyTestVolume, Target: antigravityHomeTarget}},
	}}
	fx.rt.mu.Unlock()
	_, err := fx.discovery.Discover(t.Context(), testCLIHeldHome, testCLIHeldIdentity)
	if !errors.Is(err, ErrCLIHeldHomeWritable) || len(fx.rt.roles) != 0 {
		t.Fatalf("Discover = %v after starting %v, want a refusal before any guest", err, fx.rt.roles)
	}
	if live := fx.gate.liveReadHolds(); live != 0 {
		t.Errorf("left %d read holds live", live)
	}
}
