package projectimage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	testCommit      = "6ab4e3dff2be53f74bde9b8b3150290775152f9f"
	testBaseDigest  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testImageDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testRecipe      = `{"commands":[["npm","run","lint"],["npm","run","typecheck"],["npm","test"]],"capture":"none"}`
)

type fakeSource struct {
	fetches int
	copies  int
	// sources records the repository each copy read from.
	sources []string
	// fixture writes each copied tree; nil writes the npm fixture.
	fixture func(string) error
}

func (f *fakeSource) Fetch(
	_ context.Context, repository string, repositoryID int64, commit, destination string,
) error {
	f.fetches++
	if repository != "freeasinbird/gh-imgup" || repositoryID != 1278475858 ||
		commit != testCommit {
		return errors.New("unexpected source identity")
	}
	return os.MkdirAll(destination, 0o700)
}

func (f *fakeSource) Copy(_ context.Context, source, commit, destination string) error {
	f.copies++
	f.sources = append(f.sources, source)
	if commit != testCommit {
		return errors.New("unexpected copied commit")
	}
	if f.fixture != nil {
		return f.fixture(destination)
	}
	return writeNPMFixture(destination)
}

type fakeResolver struct {
	calls int
	errs  []error
}

func (f *fakeResolver) Verify(context.Context, string, int64) error {
	f.calls++
	if f.calls <= len(f.errs) {
		return f.errs[f.calls-1]
	}
	return nil
}

func writeNPMFixture(directory string) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "package.json"), []byte(`{"scripts":{}}`), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "package-lock.json"), []byte(`{"lockfileVersion":3}`), 0o600)
}

type fakeBackend struct {
	baseDigest     string
	localDigest    string
	published      domain.ImageRef
	allowlist      []string
	provenance     []string
	provenanceSpec provenanceSpec
	pins           [][3]string
	releases       []string
	runs           []runSpec
	builds         []buildSpec
	publishes      []publishSpec
	// probe is the argv the fake treats as the cache-masked negative probe.
	probe          []string
	negativeOutput []byte
	negativeErr    error
	// probes, when set, answers a layout with one probe per toolchain: it
	// maps each masked cache to its probe, in place of probe and
	// negativeOutput.
	probes        map[string]fakeProbe
	maskedFailure string
	maskedRunErr  bool
	failRecipe    string
	// recipeOutput, when set, is the failing recipe command's whole output.
	recipeOutput []byte
	// runFault, when it holds for a run, makes the runtime fail to run it.
	runFault func(runSpec) bool
	// runAnswer, when it answers a run, replaces the fake's default result.
	runAnswer     func(runSpec) (runResult, bool)
	preflightExit int
	buildErr      error
	// buildDelay is how long the fake build takes.
	buildDelay   time.Duration
	allowlistErr error
	// publishedAllowlistErr answers the allowlist check of the published
	// reference only.
	publishedAllowlistErr error
	provenanceErr         error
	removeLocalErr        error
	containerfile         string
	cleanups              int
	discards              int
	leaseReleases         int
	logRecordBuild        bool
	recordBuildErr        error
	recordedDBs           []string
	publicationLog        []string
}

// fakeProbe is one toolchain's cache-masked negative probe and its answer.
type fakeProbe struct {
	argv     []string
	output   []byte
	exitCode int
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		baseDigest: testBaseDigest, localDigest: testImageDigest,
		published:      domain.ImageRef("127.0.0.1:5100/freeside-project-freeasinbird-gh-imgup@" + testImageDigest),
		probe:          []string{"npm", "ci", "--ignore-scripts"},
		negativeOutput: []byte("npm error request to https://registry.npmjs.org/pkg failed: ENOTFOUND"),
		negativeErr:    errors.New("exit status 1"),
	}
}

func (f *fakeBackend) ImageDigest(_ context.Context, ref string) (string, error) {
	if ref == "freeside-agent-claude:local" {
		return f.baseDigest, nil
	}
	return f.localDigest, nil
}

func (f *fakeBackend) PinBase(_ context.Context, sourceRef, privateRef, digest string) error {
	f.pins = append(f.pins, [3]string{sourceRef, privateRef, digest})
	return nil
}

func (f *fakeBackend) RemoveImage(_ context.Context, ref string) error {
	f.releases = append(f.releases, ref)
	if f.removeLocalErr != nil && len(f.builds) > 0 && ref == f.builds[0].LocalRef {
		return f.removeLocalErr
	}
	return nil
}

func (f *fakeBackend) Build(_ context.Context, spec buildSpec) error {
	f.builds = append(f.builds, spec)
	time.Sleep(f.buildDelay)
	if spec.Output != nil {
		_, _ = spec.Output.Write([]byte("STEP 1/9: FROM base\n"))
	}
	body, err := os.ReadFile(filepath.Join(spec.ContextDir, "Containerfile"))
	if err != nil {
		return err
	}
	f.containerfile = string(body)
	return f.buildErr
}

func (f *fakeBackend) CheckAllowlist(_ context.Context, ref string) error {
	f.allowlist = append(f.allowlist, ref)
	if ref == string(f.published) {
		return f.publishedAllowlistErr
	}
	return f.allowlistErr
}

func (f *fakeBackend) CheckProvenance(_ context.Context, ref string, spec provenanceSpec) error {
	f.provenance = append(f.provenance, ref)
	f.provenanceSpec = spec
	return f.provenanceErr
}

func (f *fakeBackend) Run(_ context.Context, spec runSpec) (runResult, error) {
	spec.Argv = append([]string{}, spec.Argv...)
	f.runs = append(f.runs, spec)
	if f.runFault != nil && f.runFault(spec) {
		return runResult{}, errors.New("runtime did not run the container")
	}
	if f.runAnswer != nil {
		if result, ok := f.runAnswer(spec); ok {
			return result, nil
		}
	}
	if slices.Equal(spec.Argv, []string{"true"}) {
		return runResult{ExitCode: f.preflightExit}, nil
	}
	if spec.MaskedCache != "" {
		probe, output, exitCode := f.probe, f.negativeOutput, 1
		if f.negativeErr == nil {
			exitCode = 0
		}
		if answer, ok := f.probes[spec.MaskedCache]; ok {
			probe, output, exitCode = answer.argv, answer.output, answer.exitCode
		}
		if !slices.Equal(spec.Argv, probe) {
			if spec.Argv[0] == f.maskedFailure {
				if f.maskedRunErr {
					return runResult{}, errors.New("masked runtime failed")
				}
				return runResult{ExitCode: 1, Output: []byte("masked command failed")}, nil
			}
			return runResult{ExitCode: 0}, nil
		}
		return runResult{Output: output, ExitCode: exitCode}, nil
	}
	if len(spec.Argv) > 0 && spec.Argv[0] == f.failRecipe {
		output := []byte("recipe failed")
		if f.recipeOutput != nil {
			output = f.recipeOutput
		}
		return f.emit(spec, runResult{Output: output, ExitCode: 1}), nil
	}
	return runResult{Output: []byte("ok")}, nil
}

// emit writes a run's whole output to the step's writer, as the runner's tee
// does, and returns the result with its output cut to the runner's tail.
func (f *fakeBackend) emit(spec runSpec, result runResult) runResult {
	if spec.Output != nil {
		_, _ = spec.Output.Write(result.Output)
	}
	if len(result.Output) > maxCommandOutputBytes {
		result.Output = result.Output[len(result.Output)-maxCommandOutputBytes:]
		result.Truncated = true
	}
	return result
}

func (f *fakeBackend) Publish(_ context.Context, spec publishSpec) (publication, error) {
	f.publishes = append(f.publishes, spec)
	pub := publication{
		Ref: f.published,
		cleanup: func(context.Context) error {
			f.cleanups++
			f.publicationLog = append(f.publicationLog, "cleanup")
			return nil
		},
		discard: func(context.Context) error {
			f.discards++
			f.publicationLog = append(f.publicationLog, "discard")
			return nil
		},
		release: func() error {
			f.leaseReleases++
			f.publicationLog = append(f.publicationLog, "release")
			return nil
		},
	}
	if spec.LocalRegistryPort != 0 {
		pub.recordBuild = func(db string) error {
			f.recordedDBs = append(f.recordedDBs, db)
			if f.logRecordBuild {
				f.publicationLog = append(f.publicationLog, "record-build")
			}
			return f.recordBuildErr
		}
	}
	return pub, nil
}

func validRequest() Request {
	return Request{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA: testCommit, Recipe: []byte(testRecipe),
		BaseImageRef:      domain.ImageRef("ghcr.io/freeside-ai/agent-claude@" + testBaseDigest),
		BaseBuildRef:      "freeside-agent-claude:local",
		LocalRegistryPort: 5100,
	}
}

func TestValidatePublishedRefBindsApprovedDestination(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("c", 64)
	for _, tc := range []struct {
		name string
		req  Request
		ref  domain.ImageRef
		ok   bool
	}{
		{
			name: "local registry",
			req:  validRequest(),
			ref: domain.ImageRef(
				"127.0.0.1:5100/freeside-project-freeasinbird-gh-imgup@" + digest,
			),
			ok: true,
		},
		{
			name: "remote registry",
			req: func() Request {
				req := validRequest()
				req.LocalRegistryPort = 0
				req.Registry = "registry.example.test/team"
				return req
			}(),
			ref: domain.ImageRef(
				"registry.example.test/team/freeside-project-freeasinbird-gh-imgup@" + digest,
			),
			ok: true,
		},
		{
			name: "foreign registry",
			req:  validRequest(),
			ref: domain.ImageRef(
				"registry.example.test/freeside-project-freeasinbird-gh-imgup@" + digest,
			),
		},
		{
			name: "foreign image name",
			req:  validRequest(),
			ref:  domain.ImageRef("127.0.0.1:5100/other@" + digest),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePublishedRef(tc.req, tc.ref)
			if tc.ok && err != nil {
				t.Fatalf("ValidatePublishedRef: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrProofFailed) {
				t.Fatalf("ValidatePublishedRef error = %v, want ErrProofFailed", err)
			}
		})
	}
}

func TestBuildBindsExactInputsAndProvesEveryFreshWorkspace(t *testing.T) {
	t.Parallel()
	source := &fakeSource{}
	backend := newFakeBackend()
	builder := newBuilder(source, backend, t.TempDir())
	records := 0
	builder.record = func(_ context.Context, image domain.ProjectImage) error {
		records++
		backend.publicationLog = append(backend.publicationLog, "record")
		if backend.leaseReleases != 0 {
			return errors.New("publication lease released before durable recording")
		}
		if image.ID == "" {
			return errors.New("empty recorded image")
		}
		return nil
	}
	got, err := builder.Build(t.Context(), validRequest())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got.Repository != "freeasinbird/gh-imgup" || got.RepositoryID != 1278475858 ||
		got.CommitSHA != testCommit || got.BaseImageRef != validRequest().BaseImageRef ||
		got.ImageRef != backend.published {
		t.Fatalf("result = %+v", got)
	}
	if source.fetches != 1 || source.copies != 5 {
		t.Fatalf("source fetch/copies = %d/%d, want 1/5", source.fetches, source.copies)
	}
	// The record names the exact manifest bytes the context baked and this
	// binary's preparation implementation, and the image was proven against
	// the same hashes before anything was recorded.
	wantEnvironment := domain.ProjectImageEnvironment{
		PackageJSONSHA256: manifestSHA256([]byte(`{"scripts":{}}`)),
		PackageLockSHA256: manifestSHA256([]byte(`{"lockfileVersion":3}`)),
		PreparationDigest: PreparationDigest(),
	}
	if got.Environment == nil || *got.Environment != wantEnvironment {
		t.Fatalf("environment = %+v, want %+v", got.Environment, wantEnvironment)
	}
	if backend.provenanceSpec.PackageJSONSHA256 != wantEnvironment.PackageJSONSHA256 ||
		backend.provenanceSpec.PackageLockSHA256 != wantEnvironment.PackageLockSHA256 {
		t.Fatalf("provenance spec = %+v, want the recorded manifest hashes", backend.provenanceSpec)
	}
	if len(backend.builds) != 1 || backend.builds[0].BaseDigest != testBaseDigest ||
		backend.builds[0].CommitSHA != testCommit ||
		backend.builds[0].BaseRef == validRequest().BaseBuildRef {
		t.Fatalf("build spec = %+v", backend.builds)
	}
	if len(backend.pins) != 1 ||
		backend.pins[0][0] != validRequest().BaseBuildRef ||
		backend.pins[0][1] != backend.builds[0].BaseRef ||
		backend.pins[0][2] != testBaseDigest ||
		!slices.Equal(backend.releases, []string{
			backend.builds[0].BaseRef,
			backend.builds[0].LocalRef,
		}) {
		t.Fatalf("image pins/removals = %v/%v", backend.pins, backend.releases)
	}
	if len(backend.allowlist) != 2 ||
		backend.allowlist[0] == string(backend.published) ||
		backend.allowlist[1] != string(backend.published) {
		t.Fatalf("allowlist refs = %v, want local then published", backend.allowlist)
	}
	if len(backend.provenance) != 1 || backend.provenance[0] == string(backend.published) {
		t.Fatalf("provenance refs = %v, want the local built image", backend.provenance)
	}
	if backend.leaseReleases != 1 {
		t.Fatalf("publication lease releases = %d, want 1", backend.leaseReleases)
	}
	if !slices.Equal(backend.publicationLog, []string{"record", "release"}) {
		t.Fatalf("publication lifecycle = %v, want record then release", backend.publicationLog)
	}
	if len(backend.runs) != 8 {
		t.Fatalf("runs = %d, want preflight + preparation/recipe per command + negative", len(backend.runs))
	}
	wantRecipe := [][]string{
		{"npm", "run", "lint"}, {"npm", "run", "typecheck"}, {"npm", "test"},
	}
	for index, want := range wantRecipe {
		preparation := backend.runs[1+index*2]
		recipe := backend.runs[2+index*2]
		if !slices.Equal(preparation.Argv, []string{PreparationPath}) {
			t.Errorf("preparation %d argv = %q", index, preparation.Argv)
		}
		if !slices.Equal(recipe.Argv, want) {
			t.Errorf("recipe %d argv = %q, want exact %q", index, recipe.Argv, want)
		}
		if preparation.Workspace != recipe.Workspace {
			t.Errorf("command %d preparation and recipe used different workspaces", index)
		}
		if index > 0 && recipe.Workspace == backend.runs[index*2].Workspace {
			t.Errorf("recipe %d reused the previous fresh workspace", index)
		}
	}
	if backend.runs[7].MaskedCache != NPMCachePath ||
		!slices.Equal(backend.runs[7].Argv, []string{"npm", "ci", "--ignore-scripts"}) {
		t.Fatalf("negative run = %+v", backend.runs[7])
	}
	if len(backend.publishes) != 1 || backend.publishes[0].Digest != testImageDigest {
		t.Fatalf("publish = %+v", backend.publishes)
	}
	if records != 1 || backend.cleanups != 0 || backend.discards != 0 {
		t.Fatalf("records/cleanups/discards = %d/%d/%d, want durable retain",
			records, backend.cleanups, backend.discards)
	}

	for _, forbidden := range []string{"\nENV ", "\nWORKDIR ", "\nENTRYPOINT ", "\nCMD ", "\nUSER ", "\nVOLUME "} {
		if strings.Contains(backend.containerfile, forbidden) {
			t.Errorf("generated Containerfile carries forbidden metadata %q", strings.TrimSpace(forbidden))
		}
	}
}

func TestBuildRejectsInvalidInputsBeforeSourceAccess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Request)
	}{
		{"bad repository", func(r *Request) { r.Repository = "../repo" }},
		{"missing repository id", func(r *Request) { r.RepositoryID = 0 }},
		{"short commit", func(r *Request) { r.CommitSHA = "abc" }},
		{"uppercase commit", func(r *Request) { r.CommitSHA = strings.ToUpper(r.CommitSHA) }},
		{"malformed recipe", func(r *Request) { r.Recipe = []byte(`{"commands":[]}`) }},
		{"tagged base", func(r *Request) { r.BaseImageRef = "example.test/base:latest" }},
		{"missing build ref", func(r *Request) { r.BaseBuildRef = "" }},
		{"option-shaped build ref", func(r *Request) { r.BaseBuildRef = "--help" }},
		{"digest build ref", func(r *Request) { r.BaseBuildRef = "example.test/base@sha256:abc" }},
		{"two registries", func(r *Request) { r.Registry = "registry.example.test" }},
		{"no registry", func(r *Request) { r.LocalRegistryPort = 0 }},
		{"privileged local port", func(r *Request) { r.LocalRegistryPort = 80 }},
		{"scheme in registry", func(r *Request) {
			r.LocalRegistryPort = 0
			r.Registry = "https://registry.example.test"
		}},
		{"option-shaped registry", func(r *Request) {
			r.LocalRegistryPort = 0
			r.Registry = "--help"
		}},
		{"absolute registry path", func(r *Request) {
			r.LocalRegistryPort = 0
			r.Registry = "/registry.example.test"
		}},
		{"loopback registry", func(r *Request) {
			r.LocalRegistryPort = 0
			r.Registry = "127.0.0.1:5523"
		}},
		{"localhost registry", func(r *Request) {
			r.LocalRegistryPort = 0
			r.Registry = "localhost:5000/team"
		}},
		{"bad image name", func(r *Request) { r.ImageName = "UPPER" }},
		{"bad tag", func(r *Request) { r.RefTag = "-bad" }},
		{"option-shaped dns", func(r *Request) { r.DNS = []string{"--bad"} }},
		{"credentialed build proxy", func(r *Request) {
			r.BuildProxy = "http://user:secret@proxy.example.test:8080"
		}},
		{"non-http build proxy", func(r *Request) {
			r.BuildProxy = "https://proxy.example.test:8080"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := validRequest()
			tc.mutate(&request)
			source := &fakeSource{}
			_, err := newBuilder(source, newFakeBackend(), t.TempDir()).Build(t.Context(), request)
			if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Build = %v, want ErrInvalidRequest", err)
			}
			if source.fetches != 0 {
				t.Fatal("invalid input reached repository fetch")
			}
		})
	}
}

func TestValidateRegistry(t *testing.T) {
	t.Parallel()
	for _, registry := range []string{
		"registry.example.test",
		"registry.example.test:5000/team",
		"192.168.64.1:5000",
		"[fd00::1]:5000",
	} {
		if err := ValidateRegistry(registry); err != nil {
			t.Errorf("ValidateRegistry(%q) = %v, want nil", registry, err)
		}
	}
	cases := []struct {
		registry string
		loopback bool
	}{
		{"127.0.0.1:5523", true},
		{"127.0.0.1", true},
		{"127.1.2.3:5000/team", true},
		{"localhost:5000/team", true},
		{"LOCALHOST", true},
		{"[::1]:5000", true},
		{"[::1]", true},
		{"::1/team", true},
		{"https://registry.example.test", false},
		{"--help", false},
		{"/registry.example.test", false},
		{"registry.example.test/", false},
		{"registry.example.test team", false},
		{"registry.example.test@sha256", false},
	}
	for _, tc := range cases {
		err := ValidateRegistry(tc.registry)
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("ValidateRegistry(%q) = %v, want ErrInvalidRequest", tc.registry, err)
			continue
		}
		if got := strings.Contains(err.Error(), "-local-registry-port"); got != tc.loopback {
			t.Errorf("ValidateRegistry(%q) = %v, names -local-registry-port %t, want %t",
				tc.registry, err, got, tc.loopback)
		}
	}
}

// A proof that ran and failed is a verdict on the candidate. The runtime
// faults that once shared this class are in
// TestBuildKeepsRuntimeFaultsOutOfProofFailures.
func TestBuildRefutesProofFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*fakeBackend)
	}{
		{"allowlist rejection", func(b *fakeBackend) { b.allowlistErr = errors.New("shape mismatch") }},
		{"published allowlist rejection", func(b *fakeBackend) {
			b.publishedAllowlistErr = errors.New("shape mismatch")
		}},
		{"provenance rejection", func(b *fakeBackend) {
			b.provenanceErr = errors.New("label mismatch")
		}},
		{"recipe failure", func(b *fakeBackend) { b.failRecipe = "npm" }},
		{"cache-independent hydration fails", func(b *fakeBackend) {
			b.negativeErr = nil
			b.maskedFailure = PreparationPath
		}},
		{"cache-independent recipe fails", func(b *fakeBackend) {
			b.negativeErr = nil
			b.maskedFailure = "npm"
		}},
		{"negative misses network class", func(b *fakeBackend) {
			b.negativeOutput = []byte("permission denied")
		}},
		{"published digest mismatch", func(b *fakeBackend) {
			b.published = domain.ImageRef("example.test/project@sha256:" + strings.Repeat("c", 64))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := newFakeBackend()
			tc.mutate(backend)
			_, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
			if !errors.Is(err, ErrProofFailed) {
				t.Fatalf("Build = %v, want ErrProofFailed", err)
			}
			if strings.HasPrefix(tc.name, "cache-independent") && len(backend.publishes) != 0 {
				t.Fatal("failed cache-independent proof reached publication")
			}
		})
	}
}

// The bounded tail often starts past the failing test, so the error lists the
// failing Go tests from the whole stream (#3442, F63).
func TestBuildListsFailingGoTestsTheTailCutOff(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.failRecipe = "npm"
	backend.recipeOutput = []byte("=== RUN   TestCut\n    --- FAIL: TestCut/child (0.00s)\n" +
		"FAIL\tgithub.com/example/cut\t0.2s\n" + strings.Repeat("ok  \tgithub.com/example/fine\t0.1s\n", 200))
	_, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
	if !errors.Is(err, ErrProofFailed) {
		t.Fatalf("Build = %v, want ErrProofFailed", err)
	}
	want := "failing Go tests:\n    --- FAIL: TestCut/child (0.00s)\nFAIL\tgithub.com/example/cut\t0.2s\noutput tail:\n"
	if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "github.com/example/fine") {
		t.Fatalf("Build error = %v, want the failing tests before the tail", err)
	}
}

// A drifted base tag and a runtime that couldn't run a proof's command fail
// the build without a verdict, so the publication lane retries them. These
// cases asserted ErrProofFailed before #1792 narrowed it to a proof that ran.
func TestBuildKeepsRuntimeFaultsOutOfProofFailures(t *testing.T) {
	t.Parallel()
	runtimeFailure := runtimeFault{errors.New("inspect image: exit status 1")}
	runs := func(argv0 string, masked bool) func(runSpec) bool {
		return func(spec runSpec) bool {
			return spec.Argv[0] == argv0 && (spec.MaskedCache != "") == masked
		}
	}
	cases := []struct {
		name   string
		mutate func(*fakeBackend)
	}{
		{"base digest mismatch", func(b *fakeBackend) { b.baseDigest = "sha256:" + strings.Repeat("c", 64) }},
		{"offline preflight cannot execute", func(b *fakeBackend) { b.runFault = runs("true", false) }},
		{"offline preflight exits non-zero", func(b *fakeBackend) { b.preflightExit = 125 }},
		{"positive hydration cannot execute", func(b *fakeBackend) { b.runFault = runs(PreparationPath, false) }},
		{"positive recipe cannot execute", func(b *fakeBackend) { b.runFault = runs("npm", false) }},
		{"cache-masked probe cannot execute", func(b *fakeBackend) {
			b.runFault = func(spec runSpec) bool { return slices.Equal(spec.Argv, b.probe) }
		}},
		{"cache-independent hydration cannot execute", func(b *fakeBackend) {
			b.negativeErr = nil
			b.maskedFailure = PreparationPath
			b.maskedRunErr = true
		}},
		{"cache-independent recipe cannot execute", func(b *fakeBackend) {
			b.negativeErr = nil
			b.maskedFailure = "npm"
			b.maskedRunErr = true
		}},
		{"provenance runtime fault", func(b *fakeBackend) { b.provenanceErr = runtimeFailure }},
		{"allowlist runtime fault", func(b *fakeBackend) { b.allowlistErr = runtimeFailure }},
		{"published allowlist runtime fault", func(b *fakeBackend) { b.publishedAllowlistErr = runtimeFailure }},
		{"allowlist rejection clouded by a cleanup fault", func(b *fakeBackend) {
			b.allowlistErr = errors.Join(errors.New("shape mismatch"), runtimeFailure)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := newFakeBackend()
			tc.mutate(backend)
			result, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
			if err == nil || result.ImageRef != "" {
				t.Fatalf("Build = %+v, %v, want a failed build", result, err)
			}
			if errors.Is(err, ErrProofFailed) || errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Build = %v, want an error without a verdict class", err)
			}
		})
	}
}

func TestBuildPassesInstallFailureThroughWithoutPublishing(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.buildErr = fmt.Errorf("%w:\nnpm error code EINTEGRITY", ErrInstallFailed)
	_, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
	if !errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrProofFailed) {
		t.Fatalf("Build = %v, want ErrInstallFailed alone", err)
	}
	if len(backend.runs) != 0 || len(backend.publishes) != 0 {
		t.Fatalf("runs/publications = %d/%d after a failed install, want 0/0", len(backend.runs), len(backend.publishes))
	}
}

func TestBuildProvesCacheIndependentRecipeInFreshMaskedWorkspaces(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.negativeErr = nil
	if _, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest()); err != nil {
		t.Fatal(err)
	}
	if len(backend.runs) != 14 || len(backend.publishes) != 1 {
		t.Fatalf("runs/publications = %d/%d, want 14/1", len(backend.runs), len(backend.publishes))
	}
	used := map[string]bool{backend.runs[7].Workspace: true}
	for index := range 3 {
		used[backend.runs[1+index*2].Workspace] = true
	}
	for index, argv := range [][]string{{"npm", "run", "lint"}, {"npm", "run", "typecheck"}, {"npm", "test"}} {
		preparation, command := backend.runs[8+index*2], backend.runs[9+index*2]
		if preparation.MaskedCache != NPMCachePath || command.MaskedCache != NPMCachePath ||
			!slices.Equal(preparation.Argv, []string{PreparationPath}) || !slices.Equal(command.Argv, argv) {
			t.Fatalf("masked proof %d changed preparation, recipe or masking: %+v / %+v", index, preparation, command)
		}
		if preparation.Workspace == "" || preparation.Workspace != command.Workspace || used[command.Workspace] {
			t.Fatalf("masked proof %d did not use one fresh workspace: %+v / %+v", index, preparation, command)
		}
		used[command.Workspace] = true
	}
}

// TestBuildProvesOnlyProjectImageCommands pins that the offline proof
// runs only the recipe's project_image commands: the image never runs a
// macos_host command, so its argv must not reach the build backend in
// either the positive or the cache-masked pass.
func TestBuildProvesOnlyProjectImageCommands(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.negativeErr = nil
	request := validRequest()
	request.Recipe = []byte(`{"commands":[["npm","run","lint"],` +
		`{"argv":["xcodebuild","test"],"room":"macos_host"},["npm","test"]],"capture":"none"}`)
	if _, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	var recipeRuns [][]string
	for _, run := range backend.runs {
		if slices.Contains(run.Argv, "xcodebuild") {
			t.Fatalf("macos_host command reached the build backend: %+v", run)
		}
		if len(run.Argv) > 0 && run.Argv[0] == "npm" && !slices.Equal(run.Argv, []string{"npm", "ci", "--ignore-scripts"}) {
			recipeRuns = append(recipeRuns, run.Argv)
		}
	}
	want := [][]string{{"npm", "run", "lint"}, {"npm", "test"}, {"npm", "run", "lint"}, {"npm", "test"}}
	if !slices.EqualFunc(recipeRuns, want, slices.Equal) {
		t.Fatalf("recipe runs = %q, want the project_image commands in the positive and masked passes %q", recipeRuns, want)
	}
}

// TestBuildProofSkipsHistoryCommands pins that the offline proof leaves
// out a project_image command that asks for history: the proof has no
// candidate, so it has no base and head to give the command.
func TestBuildProofSkipsHistoryCommands(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.negativeErr = nil
	request := validRequest()
	request.Recipe = []byte(`{"commands":[["npm","run","lint"],` +
		`{"argv":["bash","scripts/check-commit-messages.sh"],"room":"project_image","history":true},` +
		`["npm","test"]],"capture":"none"}`)
	if _, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	var recipeRuns [][]string
	for _, run := range backend.runs {
		if slices.Contains(run.Argv, "scripts/check-commit-messages.sh") {
			t.Fatalf("history command reached the build backend: %+v", run)
		}
		if len(run.Argv) > 0 && run.Argv[0] == "npm" && !slices.Equal(run.Argv, []string{"npm", "ci", "--ignore-scripts"}) {
			recipeRuns = append(recipeRuns, run.Argv)
		}
	}
	want := [][]string{{"npm", "run", "lint"}, {"npm", "test"}, {"npm", "run", "lint"}, {"npm", "test"}}
	if !slices.EqualFunc(recipeRuns, want, slices.Equal) {
		t.Fatalf("recipe runs = %q, want the proof commands in the positive and masked passes %q", recipeRuns, want)
	}
}

func TestBuildContextWithRestrictiveUmask(t *testing.T) {
	if os.Getenv("FREESIDE_TEST_BUILD_CONTEXT_UMASK") == "1" {
		// The child runs only this test; the test it delegates to calls
		// t.Parallel() itself, and a second call panics.
		TestBuildContextPreparationBindsNPMInputs(t)
		return
	}
	t.Parallel()
	// Change the process-wide umask only in a child, isolated from other tests.
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `umask 077; exec "$@"`, "sh", os.Args[0], "-test.run=^TestBuildContextWithRestrictiveUmask$") //nolint:gosec // G204: this test executable and fixed shell script
	cmd.Env = append(os.Environ(), "FREESIDE_TEST_BUILD_CONTEXT_UMASK=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restrictive-umask build context: %v\n%s", err, output)
	}
}

func TestBuildReverifiesRepositoryIdentityAfterFetch(t *testing.T) {
	t.Parallel()
	resolver := &fakeResolver{}
	builder := newBuilder(&fakeSource{}, newFakeBackend(), t.TempDir())
	builder.resolver = resolver
	if _, err := builder.Build(t.Context(), validRequest()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if resolver.calls != 2 {
		t.Fatalf("resolver calls = %d, want 2 (pre- and post-fetch)", resolver.calls)
	}
}

func TestBuildRefutesRepositoryIdentityDriftAfterFetch(t *testing.T) {
	t.Parallel()
	drift := fmt.Errorf("repository freeasinbird/gh-imgup resolved to id 999: %w", ErrInvalidRequest)
	resolver := &fakeResolver{errs: []error{nil, drift}}
	source := &fakeSource{}
	backend := newFakeBackend()
	builder := newBuilder(source, backend, t.TempDir())
	builder.resolver = resolver
	_, err := builder.Build(t.Context(), validRequest())
	if !errors.Is(err, ErrProofFailed) {
		t.Fatalf("Build = %v, want ErrProofFailed", err)
	}
	if source.fetches != 1 || source.copies != 0 {
		t.Fatalf("source fetch/copies = %d/%d, want 1/0 (fail before materialization)", source.fetches, source.copies)
	}
	if len(backend.builds) != 0 || len(backend.publishes) != 0 {
		t.Fatalf("backend builds/publishes = %d/%d, want 0/0", len(backend.builds), len(backend.publishes))
	}
}

func TestBuildCleansPublicationWhenDurableRecordingFails(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	builder := newBuilder(&fakeSource{}, backend, t.TempDir())
	builder.record = func(context.Context, domain.ProjectImage) error {
		backend.publicationLog = append(backend.publicationLog, "record")
		return errors.New("database unavailable")
	}
	got, err := builder.Build(t.Context(), validRequest())
	if err == nil || got.ID != "" ||
		!strings.Contains(err.Error(), "record project image") {
		t.Fatalf("Build = %+v, %v; want recording failure", got, err)
	}
	if backend.cleanups != 1 || backend.discards != 1 {
		t.Fatalf("publication cleanups/discards = %d/%d, want 1/1",
			backend.cleanups, backend.discards)
	}
	if backend.leaseReleases != 1 {
		t.Fatalf("publication lease releases = %d, want 1", backend.leaseReleases)
	}
	if !slices.Equal(backend.publicationLog, []string{"record", "discard", "cleanup", "release"}) {
		t.Fatalf(
			"publication lifecycle = %v, want record then discard then cleanup then release",
			backend.publicationLog,
		)
	}
	if !slices.Contains(backend.releases, backend.builds[0].LocalRef) {
		t.Fatalf("image removals = %v, want local build removed", backend.releases)
	}
}

func TestBuildDiscardsSeededPublicationWhenPublishedProofFails(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.published = domain.ImageRef("example.test/project@sha256:" + strings.Repeat("c", 64))
	got, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
	if !errors.Is(err, ErrProofFailed) || got.ID != "" {
		t.Fatalf("Build = %+v, %v; want published-proof failure", got, err)
	}
	if backend.discards != 1 || backend.cleanups != 1 {
		t.Fatalf("publication discards/cleanups = %d/%d, want 1/1",
			backend.discards, backend.cleanups)
	}
	if !slices.Equal(backend.publicationLog, []string{"discard", "cleanup", "release"}) {
		t.Fatalf(
			"publication lifecycle = %v, want discard then cleanup then release",
			backend.publicationLog,
		)
	}
}

func TestBuildThreadsRecordedRefLookupIntoPublish(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	builder := newBuilder(&fakeSource{}, backend, t.TempDir())
	lookups := 0
	builder.lookupRecordedRef = func(context.Context, string) (bool, error) {
		lookups++
		return true, nil
	}
	if _, err := builder.Build(t.Context(), validRequest()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(backend.publishes) != 1 || backend.publishes[0].RefRecorded == nil {
		t.Fatal("Build did not hand the recorded-reference guard to Publish")
	}
	if recorded, err := backend.publishes[0].RefRecorded(t.Context(), "ref"); err != nil ||
		!recorded || lookups != 1 {
		t.Fatalf("RefRecorded = %v, %v (lookups %d), want the builder's lookup", recorded, err, lookups)
	}
}

func TestBuildRemovesLocalImageAfterPostBuildFailure(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.provenanceErr = errors.New("label mismatch")

	_, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
	if !errors.Is(err, ErrProofFailed) {
		t.Fatalf("Build = %v, want ErrProofFailed", err)
	}
	if !slices.Contains(backend.releases, backend.builds[0].LocalRef) {
		t.Fatalf("image removals = %v, want local build removed", backend.releases)
	}
}

func TestBuildFailsWhenLocalImageRemovalFails(t *testing.T) {
	t.Parallel()
	backend := newFakeBackend()
	backend.removeLocalErr = errors.New("runtime unavailable")

	got, err := newBuilder(&fakeSource{}, backend, t.TempDir()).Build(t.Context(), validRequest())
	if err == nil || got.ID != "" || !strings.Contains(err.Error(), "remove local project image") {
		t.Fatalf("Build = %+v, %v; want local image cleanup failure", got, err)
	}
}

func TestBuildContextRejectsSymlinkedManifest(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "real.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.json", filepath.Join(source, "package.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "package-lock.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := createBuildContext(filepath.Join(t.TempDir(), "context"), source, validRequest(), "sha256:recipe")
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("createBuildContext = %v, want non-regular refusal", err)
	}
}

func TestBuildContextRejectsAlternateNPMInputs(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"npm-shrinkwrap.json", ".npmrc"} {
		t.Run(name, func(t *testing.T) {
			source := t.TempDir()
			if err := writeNPMFixture(source); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, name), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := createBuildContext(
				filepath.Join(t.TempDir(), "context"),
				source,
				validRequest(),
				"sha256:recipe",
			)
			if err == nil || !strings.Contains(err.Error(), "unsupported npm input "+name) {
				t.Fatalf("createBuildContext = %v, want alternate npm input refusal", err)
			}
		})
	}
}

func TestBuildContextPreparationBindsNPMInputs(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	if err := writeNPMFixture(source); err != nil {
		t.Fatal(err)
	}
	contextDir := filepath.Join(t.TempDir(), "context")
	layout, err := createBuildContext(contextDir, source, validRequest(), "sha256:recipe")
	if err != nil {
		t.Fatal(err)
	}
	if layout != (domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}) {
		t.Fatalf("layout = %+v, want npm at the root", layout)
	}
	preparation, err := os.ReadFile(filepath.Join(contextDir, "prepare")) //nolint:gosec // fixed file under test-owned build context
	if err != nil {
		t.Fatal(err)
	}
	containerfile, err := os.ReadFile(filepath.Join(contextDir, "Containerfile")) //nolint:gosec // fixed file under test-owned build context
	if err != nil {
		t.Fatal(err)
	}
	launcherPath := filepath.Join(contextDir, "toolchain-launcher")
	launcher, err := os.ReadFile(launcherPath) //nolint:gosec // fixed file under test-owned build context
	if err != nil {
		t.Fatal(err)
	}
	launcherInfo, err := os.Stat(launcherPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(launcher, []byte(nodeToolchainLauncher)) || launcherInfo.Mode().Perm() != 0o755 {
		t.Fatal("generated Node toolchain launcher differs from the fixed executable input")
	}
	for _, freshBinding := range []string{
		"#!/usr/bin/busybox sh",
		"toolchain=$(/usr/bin/busybox mktemp -d /tmp/freeside-project-node.XXXXXX)",
		"owned_toolchain=true",
		"export FREESIDE_PROJECT_NODE_ROOT=$toolchain",
		"trap '/usr/bin/busybox rm -rf \"$toolchain\"' EXIT",
		"/usr/bin/busybox xz -dc " + nodeToolchainArchivePath,
		"/usr/bin/busybox tar -xf - -C \"$toolchain\" --strip-components=1",
		"if [ \"$owned_toolchain\" = false ]; then",
		"exec \"$@\"",
		"\"$@\"",
	} {
		if !strings.Contains(string(launcher), freshBinding) {
			t.Errorf("Node toolchain launcher omits fresh bound execution step %q", freshBinding)
		}
	}
	// Every process in a project room gets the baked npm configuration, not
	// only the preparation helper, so a writer's own npm ci stays offline.
	const launcherConfig = "export NPM_CONFIG_GLOBALCONFIG=/usr/local/etc/npmrc NPM_CONFIG_USERCONFIG=/dev/null\n" +
		"case \"${0##*/}\" in"
	if !strings.Contains(string(launcher), launcherConfig) {
		t.Errorf("Node toolchain launcher does not fix the npm configuration before dispatch")
	}
	// The writer runs unprivileged, and npm writes the cache owner-only.
	if !strings.Contains(string(containerfile), "chmod -R a+rX "+NPMCachePath+"\n") {
		t.Error("cache warming does not open the baked cache for reading")
	}
	for _, manifest := range []string{"package.json", "package-lock.json"} {
		if !strings.Contains(
			string(preparation),
			"cmp -s "+manifest+" /opt/freeside/project-seed/"+manifest,
		) {
			t.Errorf("preparation does not bind baked %s", manifest)
		}
	}
	for _, unsupported := range []string{"npm-shrinkwrap.json", ".npmrc"} {
		if !strings.Contains(string(preparation), "[ -e "+unsupported+" ]") {
			t.Errorf("preparation does not reject %s", unsupported)
		}
	}
	for _, fixedConfig := range []string{
		"NPM_CONFIG_GLOBALCONFIG=/usr/local/etc/npmrc",
		"NPM_CONFIG_USERCONFIG=/dev/null",
	} {
		if !strings.Contains(string(preparation), fixedConfig) {
			t.Errorf("preparation does not fix %s", fixedConfig)
		}
		if !strings.Contains(string(containerfile), fixedConfig) {
			t.Errorf("cache warming does not fix %s", fixedConfig)
		}
	}
	if !strings.Contains(string(preparation), "exec npm ci --ignore-scripts") {
		t.Error("preparation permits candidate lifecycle scripts")
	}
	for _, toolchainBinding := range []string{
		"ARG PROJECT_TOOLCHAIN_BASE_IMAGE=" + nodeToolchainBaseImage,
		"ARG PROJECT_NODE_VERSION=" + nodeToolchainVersion,
		"ARG PROJECT_NODE_SHA256=" + nodeToolchainArchiveSHA256,
		"FROM ${PROJECT_TOOLCHAIN_BASE_IMAGE} AS project-toolchain",
		"COPY --from=project-toolchain /opt/freeside/project-toolchain/node.tar.xz " +
			nodeToolchainArchivePath,
		`RUN ["/usr/bin/busybox", "rm", "-f", "` + nodeLauncherPath + `", "` +
			npmLauncherPath + `", "` + npxLauncherPath + `"]`,
		"COPY toolchain-launcher " + nodeLauncherPath,
		"COPY toolchain-launcher " + npmLauncherPath,
		"COPY toolchain-launcher " + npxLauncherPath,
		"ai.freeside.project.toolchain.node.version=\"${PROJECT_NODE_VERSION}\"",
		"ai.freeside.project.toolchain.node.archive-sha256=\"${PROJECT_NODE_SHA256}\"",
	} {
		if !strings.Contains(string(containerfile), toolchainBinding) {
			t.Errorf("generated Containerfile omits toolchain binding %q", toolchainBinding)
		}
	}
	// The launcher paths must be cleared by a base-independent mechanism before
	// the COPY lands each fresh regular file, so COPY never follows a symlink an
	// approved base carries at those paths (#518).
	clearLaunchers := `RUN ["/usr/bin/busybox", "rm", "-f", "` + nodeLauncherPath + `", "` +
		npmLauncherPath + `", "` + npxLauncherPath + `"]`
	clearAt := strings.Index(string(containerfile), clearLaunchers)
	copyNodeAt := strings.Index(string(containerfile), "COPY toolchain-launcher "+nodeLauncherPath)
	if clearAt < 0 || copyNodeAt < 0 || clearAt >= copyNodeAt {
		t.Errorf(
			"generated Containerfile does not clear launcher paths before the toolchain COPY (clear=%d, copy=%d)",
			clearAt, copyNodeAt)
	}
}

func TestBuildFromLocalSourceMakesNoForgeRequest(t *testing.T) {
	t.Parallel()
	source := &fakeSource{}
	resolver := &fakeResolver{}
	builder := newBuilder(source, newFakeBackend(), t.TempDir())
	builder.resolver = resolver
	request := validRequest()
	request.SourceDir = "/publication/checkout"
	got, err := builder.Build(t.Context(), request)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if source.fetches != 0 || resolver.calls != 0 {
		t.Fatalf("fetches = %d, identity checks = %d; a local-source build makes neither",
			source.fetches, resolver.calls)
	}
	// Every workspace, the build context's and each proof's, is materialized
	// from the caller's checkout at the requested commit.
	if source.copies != 5 || slices.ContainsFunc(source.sources, func(dir string) bool {
		return dir != request.SourceDir
	}) {
		t.Fatalf("copies read from %v, want five from %s", source.sources, request.SourceDir)
	}
	if got.CommitSHA != testCommit || got.Repository != request.Repository ||
		got.RepositoryID != request.RepositoryID || got.Environment == nil ||
		got.Environment.PackageLockSHA256 != manifestSHA256([]byte(`{"lockfileVersion":3}`)) {
		t.Fatalf("result = %+v", got)
	}
}

func TestBuildRecordsRegistryBuildBeforeRecorderAndFailsClosed(t *testing.T) {
	t.Parallel()
	const dbPath = "/state/freeside.db"

	t.Run("writes build record before image row while lease is held", func(t *testing.T) {
		t.Parallel()
		backend := newFakeBackend()
		backend.logRecordBuild = true
		builder := newBuilder(&fakeSource{}, backend, t.TempDir())
		builder.databasePath = dbPath
		builder.record = func(context.Context, domain.ProjectImage) error {
			backend.publicationLog = append(backend.publicationLog, "record-image")
			return nil
		}
		if _, err := builder.Build(t.Context(), validRequest()); err != nil {
			t.Fatalf("Build: %v", err)
		}
		if !slices.Equal(backend.recordedDBs, []string{dbPath}) {
			t.Fatalf("recordedDBs = %v, want [%s]", backend.recordedDBs, dbPath)
		}
		if want := []string{"record-build", "record-image", "release"}; !slices.Equal(backend.publicationLog, want) {
			t.Fatalf("publicationLog = %v, want %v", backend.publicationLog, want)
		}
	})

	t.Run("build record failure aborts before image row and cleans up", func(t *testing.T) {
		t.Parallel()
		backend := newFakeBackend()
		backend.logRecordBuild = true
		backend.recordBuildErr = errors.New("disk full")
		builder := newBuilder(&fakeSource{}, backend, t.TempDir())
		builder.databasePath = dbPath
		recorded := false
		builder.record = func(context.Context, domain.ProjectImage) error {
			recorded = true
			return nil
		}
		if _, err := builder.Build(t.Context(), validRequest()); err == nil {
			t.Fatal("Build succeeded despite build-record failure")
		}
		if recorded {
			t.Fatal("Build recorded image row after build-record failure")
		}
		if want := []string{"record-build", "discard", "cleanup", "release"}; !slices.Equal(backend.publicationLog, want) {
			t.Fatalf("publicationLog = %v, want %v", backend.publicationLog, want)
		}
	})

	t.Run("shared registry has no build record hook", func(t *testing.T) {
		t.Parallel()
		backend := newFakeBackend()
		backend.published = domain.ImageRef("ghcr.io/acme/freeside-project-freeasinbird-gh-imgup@" + testImageDigest)
		builder := newBuilder(&fakeSource{}, backend, t.TempDir())
		builder.databasePath = dbPath
		req := validRequest()
		req.LocalRegistryPort = 0
		req.Registry = "ghcr.io/acme"
		if _, err := builder.Build(t.Context(), req); err != nil {
			t.Fatalf("Build: %v", err)
		}
		if len(backend.recordedDBs) != 0 {
			t.Fatalf("shared registry recorded dbs %v, want none", backend.recordedDBs)
		}
	})
}

func TestSelectInputLayoutCountsADanglingManifestAndDefaultsToNPM(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	layout, err := selectInputLayout(empty, "", "")
	if err != nil || layout != (domain.ProjectImageInputLayout{Toolchain: domain.ProjectToolchainNPM}) {
		t.Fatalf("selectInputLayout(no manifests) = %+v, %v; want the npm layout", layout, err)
	}
	if _, err := createBuildContext(filepath.Join(t.TempDir(), "context"), empty, validRequest(), "sha256:recipe"); err == nil ||
		!strings.Contains(err.Error(), "copy package.json") {
		t.Fatalf("createBuildContext(no manifests) = %v, want the missing package.json named", err)
	}
	dangling := t.TempDir()
	if err := os.Symlink("absent.json", filepath.Join(dangling, "package.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dangling, "go.mod"), []byte("module example.test/m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	layout, err = selectInputLayout(dangling, "", "")
	if err != nil || layout.Toolchain != domain.ProjectToolchainNPM {
		t.Fatalf("selectInputLayout(dangling package.json beside go.mod) = %+v, %v; want npm", layout, err)
	}
}

func TestBuildContextWritesAnExecutablePreparationHelper(t *testing.T) {
	t.Parallel()
	source := t.TempDir()
	if err := writeNPMFixture(source); err != nil {
		t.Fatal(err)
	}
	contextDir := filepath.Join(t.TempDir(), "context")
	if _, err := createBuildContext(contextDir, source, validRequest(), "sha256:recipe"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(contextDir, "prepare"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("preparation helper mode = %v, want owner-executable", info.Mode().Perm())
	}
}

func TestBuildNamesItsScratchDirectoryWithTheSweptPrefix(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	var scratchDirs []string
	source := &fakeSource{fixture: func(destination string) error {
		scratchDirs = append(scratchDirs, filepath.Dir(destination))
		return writeNPMFixture(destination)
	}}
	if _, err := newBuilder(source, newFakeBackend(), tempDir).Build(t.Context(), validRequest()); err != nil {
		t.Fatal(err)
	}
	if len(scratchDirs) == 0 {
		t.Fatal("Build materialized no workspace")
	}
	for _, dir := range scratchDirs {
		if filepath.Dir(dir) != tempDir || !strings.HasPrefix(filepath.Base(dir), ScratchDirPrefix) {
			t.Fatalf("workspace parent = %q, want a %q directory under %q", dir, ScratchDirPrefix, tempDir)
		}
	}
}
