package ward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func verificationProjectImage(t *testing.T, preparation []string) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
		PreparationCommand: preparation,
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func verificationProjectImageWithRecipe(t *testing.T, recipe []byte) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("a", 40),
		RecipeDigest:       verify.RecipeDigest(recipe),
		PreparationCommand: []string{"prepare", "--offline"},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("d", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func verificationRunner(
	t *testing.T,
	runtime *fakeRuntime,
	results []verify.StepResult,
	calls *[][]string,
) verificationCommand {
	t.Helper()
	return func(_ context.Context, _ string, args []string, _ int64) (verify.StepResult, error) {
		call := append([]string{}, args...)
		*calls = append(*calls, call)
		var cidPath, token string
		for index := 0; index+1 < len(args); index++ {
			switch args[index] {
			case "--cidfile":
				cidPath = args[index+1]
			case "--label":
				token = strings.TrimPrefix(args[index+1], ownershipLabelKey+"=")
			}
		}
		id := fmt.Sprintf("verification-%d", len(*calls))
		if err := os.WriteFile(cidPath, []byte(id+"\n"), 0o600); err != nil {
			return verify.StepResult{}, err
		}
		runtime.mu.Lock()
		runtime.ctrs[id] = &fakeCtr{spec: ContainerSpec{
			Labels: []Label{{Key: ownershipLabelKey, Value: token}},
		}, stopped: true, created: "created-" + id}
		runtime.mu.Unlock()
		return results[len(*calls)-1], nil
	}
}

func TestProjectImageRoomRunsPreparationAndRecipeNetworkless(t *testing.T) {
	runtime := newFakeRuntime(t)
	var calls [][]string
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
		runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
		nil,
		verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	workspace := t.TempDir()
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-enter-container")
	resolved, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	result, err := room.Run(t.Context(), workspace, []string{"verify", "argument with spaces"})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	if len(calls) != 2 {
		t.Fatalf("run calls = %d, want 2", len(calls))
	}
	for _, call := range calls {
		for _, required := range []string{
			"--cidfile", "--label", "--network", "none",
			"--volume", resolved + ":/workspace", "--workdir", "/workspace",
			"--env", "HOME=/tmp/freeside-home", "LC_ALL=C", "--",
			string(room.image.ImageRef),
		} {
			if !slices.Contains(call, required) {
				t.Errorf("call lacks %q: %q", required, call)
			}
		}
		if slices.Contains(call, "must-not-enter-container") {
			t.Fatal("host credential entered verification container argv")
		}
	}
	if !slices.Equal(calls[0][len(calls[0])-2:], []string{"prepare", "--offline"}) {
		t.Errorf("preparation argv = %q", calls[0])
	}
	if !slices.Equal(calls[1][len(calls[1])-2:], []string{"verify", "argument with spaces"}) {
		t.Errorf("recipe argv = %q", calls[1])
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.ctrs) != 0 {
		t.Fatalf("owned verification containers survived: %v", runtime.ctrs)
	}
}

func TestProjectImageRoomReadsBoundRecipeWithoutWorkspace(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["npm","test"]],"capture":"none"}`)
	runtime := newFakeRuntime(t)
	var calls [][]string
	var maxOutput int64
	runner := verificationRunner(
		t, runtime, []verify.StepResult{{Output: recipe}}, &calls,
	)
	room := newProjectImageRoom(
		"container", verificationProjectImageWithRecipe(t, recipe), runtime, nil,
		func(ctx context.Context, path string, args []string, max int64) (verify.StepResult, error) {
			maxOutput = max
			return runner(ctx, path, args, max)
		}, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	got, err := room.ReadRecipe(t.Context())
	if err != nil || !bytes.Equal(got, recipe) {
		t.Fatalf("ReadRecipe = %q, %v", got, err)
	}
	if len(calls) != 1 {
		t.Fatalf("recipe extraction calls = %d, want 1", len(calls))
	}
	call := calls[0]
	for _, forbidden := range []string{"--volume", "--workdir", "--env"} {
		if slices.Contains(call, forbidden) {
			t.Fatalf("recipe extraction carries %q: %q", forbidden, call)
		}
	}
	for _, required := range []string{"--network", "none", "--", string(room.image.ImageRef)} {
		if !slices.Contains(call, required) {
			t.Errorf("recipe extraction lacks %q: %q", required, call)
		}
	}
	if !slices.Equal(call[len(call)-2:], []string{"/bin/cat", ProjectRecipePath}) {
		t.Errorf("recipe extraction argv = %q", call)
	}
	if maxOutput != verify.DefaultMaxRecipeBytes {
		t.Errorf("recipe extraction output cap = %d, want %d", maxOutput, verify.DefaultMaxRecipeBytes)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.ctrs) != 0 {
		t.Fatalf("owned recipe-extraction containers survived: %v", runtime.ctrs)
	}
}

func TestProjectImageRoomRejectsUnauthenticatedRecipeOutput(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["npm","test"]],"capture":"none"}`)
	tests := []struct {
		name   string
		result verify.StepResult
	}{
		{"digest mismatch", verify.StepResult{Output: []byte(`{"commands":[["other"]],"capture":"none"}`)}},
		{"truncated", verify.StepResult{Output: recipe, Truncated: true}},
		{"nonzero exit", verify.StepResult{ExitCode: 7, Output: []byte("cat failed")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runtime := newFakeRuntime(t)
			var calls [][]string
			room := newProjectImageRoom(
				"container", verificationProjectImageWithRecipe(t, recipe), runtime, nil,
				verificationRunner(t, runtime, []verify.StepResult{tc.result}, &calls),
				verify.DefaultMaxRoomOutputBytes,
				DefaultLaunchSize(LaunchVerification),
			)
			if _, err := room.ReadRecipe(t.Context()); err == nil {
				t.Fatal("ReadRecipe accepted unauthenticated output")
			}
		})
	}
}

func TestProjectImageRoomRecipeCancellationStillReapsOwnedContainer(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["npm","test"]],"capture":"none"}`)
	runtime := newFakeRuntime(t)
	var calls [][]string
	ctx, cancel := context.WithCancel(t.Context())
	runner := verificationRunner(t, runtime, []verify.StepResult{{ExitCode: -1}}, &calls)
	room := newProjectImageRoom(
		"container", verificationProjectImageWithRecipe(t, recipe), runtime, nil,
		func(runCtx context.Context, path string, args []string, max int64) (verify.StepResult, error) {
			result, err := runner(runCtx, path, args, max)
			cancel()
			return result, err
		}, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	if _, err := room.ReadRecipe(ctx); err == nil {
		t.Fatal("canceled recipe extraction returned no error")
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.ctrs) != 0 {
		t.Fatal("canceled recipe extraction left its owned container")
	}
}

// A verification command's output keeps its end, where a failing command
// prints its diagnosis, and the truncation is reported.
func TestVerificationOutputKeepsItsTail(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runtime")
	execfixture.Write(t, path, []byte("#!/bin/sh\nprintf 'noise-'\nprintf 'FAIL\\n' >&2\nexit 1\n"), 0o700)
	result, err := runVerificationCommand(t.Context(), path, nil, 5)
	if err != nil || result.ExitCode != 1 || string(result.Output) != "FAIL\n" || !result.Truncated {
		t.Fatalf("runVerificationCommand = %#v, %v; want the last 5 bytes, truncated, exit 1", result, err)
	}
}

// Recipe extraction still fails closed on output past its cap, whichever
// end the bound keeps.
func TestRecipeReadCommandFailsClosedOnTruncation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runtime")
	execfixture.Write(t, path, []byte("#!/bin/sh\nprintf '0123456789'\n"), 0o700)
	result, err := runRecipeReadCommand(t.Context(), path, nil, 4)
	if err != nil || !result.Truncated {
		t.Fatalf("over-cap recipe stdout = %#v, %v; want Truncated for ReadRecipe to refuse", result, err)
	}
	execfixture.Write(t, path, []byte("#!/bin/sh\nprintf '0123456789' >&2\n"), 0o700)
	if _, err := runRecipeReadCommand(t.Context(), path, nil, 4); err == nil {
		t.Fatal("over-cap recipe extraction diagnostics were accepted")
	}
}

func TestRecipeReadCommandSeparatesRuntimeDiagnostics(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runtime")
	execfixture.Write(t, path, []byte("#!/bin/sh\nprintf 'runtime progress\\n' >&2\nprintf 'recipe bytes'\n"), 0o700)
	result, err := runRecipeReadCommand(t.Context(), path, nil, 1<<10)
	if err != nil || result.ExitCode != 0 || result.Truncated || string(result.Output) != "recipe bytes" {
		t.Fatalf("runRecipeReadCommand = %#v, %v", result, err)
	}
}

func TestProjectImageRoomStopsAfterPreparationFailure(t *testing.T) {
	t.Parallel()
	runtime := newFakeRuntime(t)
	var calls [][]string
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare"}), runtime,
		verificationRunner(t, runtime, []verify.StepResult{{ExitCode: 7, Output: []byte("failed")}}, &calls),
		nil,
		verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	result, err := room.Run(t.Context(), t.TempDir(), []string{"verify"})
	if err != nil || result.ExitCode != 7 || string(result.Output) != "failed" {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	if len(calls) != 1 {
		t.Fatalf("run calls = %d, want preparation only", len(calls))
	}
}

func TestProjectImageRoomCancellationStillReapsOwnedContainer(t *testing.T) {
	t.Parallel()
	runtime := newFakeRuntime(t)
	var calls [][]string
	ctx, cancel := context.WithCancel(t.Context())
	runner := verificationRunner(t, runtime, []verify.StepResult{{ExitCode: -1}}, &calls)
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare"}), runtime,
		func(runCtx context.Context, path string, args []string, max int64) (verify.StepResult, error) {
			result, err := runner(runCtx, path, args, max)
			cancel()
			return result, err
		}, nil, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	result, err := room.Run(ctx, t.TempDir(), []string{"verify"})
	if err != nil || result.ExitCode != -1 {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if len(runtime.ctrs) != 0 {
		t.Fatal("canceled verification left its owned container")
	}
}

func TestProjectImageRoomRefusesForeignRuntimeIdentity(t *testing.T) {
	t.Parallel()
	runtime := newFakeRuntime(t)
	runner := func(_ context.Context, _ string, args []string, _ int64) (verify.StepResult, error) {
		var cidPath string
		for index := 0; index+1 < len(args); index++ {
			if args[index] == "--cidfile" {
				cidPath = args[index+1]
			}
		}
		if err := os.WriteFile(cidPath, []byte("foreign-container\n"), 0o600); err != nil {
			return verify.StepResult{}, err
		}
		runtime.mu.Lock()
		runtime.ctrs["foreign-container"] = &fakeCtr{spec: ContainerSpec{
			Labels: []Label{{Key: ownershipLabelKey, Value: "foreign"}},
		}, stopped: true, created: "foreign"}
		runtime.mu.Unlock()
		return verify.StepResult{}, nil
	}
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare"}), runtime,
		runner, nil, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	if _, err := room.Run(t.Context(), t.TempDir(), []string{"verify"}); err == nil ||
		!strings.Contains(err.Error(), "foreign") {
		t.Fatalf("foreign identity error = %v", err)
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if _, exists := runtime.ctrs["foreign-container"]; !exists {
		t.Fatal("foreign container was deleted")
	}
}

// cidfileArg returns the --cidfile path a room passed to the runtime CLI.
func cidfileArg(args []string) string {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == "--cidfile" {
			return args[index+1]
		}
	}
	return ""
}

// An unbound room's cidfile sits in a fresh private directory, not loose in
// the shared temporary directory, where another local user could plant a
// symlink at the name before the CLI writes it.
func TestProjectImageRoomKeepsTheCIDFileInPrivateScratch(t *testing.T) {
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil { //nolint:gosec // models a world-readable shared temp directory
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", shared)
	runtime := newFakeRuntime(t)
	var parents []string
	runner := func(_ context.Context, _ string, args []string, _ int64) (verify.StepResult, error) {
		cidPath := cidfileArg(args)
		parent := filepath.Dir(cidPath)
		info, err := os.Lstat(parent)
		if err != nil {
			return verify.StepResult{}, err
		}
		if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("cidfile parent %s mode = %s, want a private directory", parent, info.Mode())
		}
		parents = append(parents, parent)
		id := fmt.Sprintf("verification-%d", len(parents))
		if err := os.WriteFile(cidPath, []byte(id+"\n"), 0o600); err != nil {
			return verify.StepResult{}, err
		}
		owner := strings.TrimPrefix(args[slices.Index(args, "--label")+1], ownershipLabelKey+"=")
		runtime.mu.Lock()
		runtime.ctrs[id] = &fakeCtr{spec: ContainerSpec{
			Labels: []Label{{Key: ownershipLabelKey, Value: owner}},
		}, stopped: true, created: "created-" + id}
		runtime.mu.Unlock()
		return verify.StepResult{}, nil
	}
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare"}), runtime,
		runner, nil, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	if _, err := room.Run(t.Context(), t.TempDir(), []string{"verify"}); err != nil {
		t.Fatal(err)
	}
	if len(parents) == 0 {
		t.Fatal("runner never ran")
	}
	for _, parent := range parents {
		if parent == shared || filepath.Clean(parent) == filepath.Clean(os.TempDir()) {
			t.Fatalf("cidfile parent = %s, want a private directory beneath it", parent)
		}
		if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cidfile scratch %s left behind: %v", parent, err)
		}
	}
}

// A cidfile swapped for a symlink is not read through: the call fails as an
// identity error and the link's target keeps its bytes.
func TestProjectImageRoomRefusesASubstitutedCIDFile(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(outside, []byte("verification-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runtime := newFakeRuntime(t)
	runner := func(_ context.Context, _ string, args []string, _ int64) (verify.StepResult, error) {
		owner := strings.TrimPrefix(args[slices.Index(args, "--label")+1], ownershipLabelKey+"=")
		runtime.mu.Lock()
		runtime.ctrs["verification-1"] = &fakeCtr{spec: ContainerSpec{
			Labels: []Label{{Key: ownershipLabelKey, Value: owner}},
		}, stopped: true, created: "created-verification-1"}
		runtime.mu.Unlock()
		return verify.StepResult{}, os.Symlink(outside, cidfileArg(args))
	}
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare"}), runtime,
		runner, nil, verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	if _, err := room.Run(t.Context(), t.TempDir(), []string{"verify"}); err == nil {
		t.Fatal("a symlinked cidfile was accepted")
	}
	body, err := os.ReadFile(outside) //nolint:gosec // test fixture path
	if err != nil || string(body) != "verification-1\n" {
		t.Fatalf("outside file = %q, %v; want it untouched", body, err)
	}
}

// A project image rebuilt at a candidate's head (plan §5.7, the policy-gated
// rebuild) is an image record like any other, and the room it verifies in
// holds no route out: the rebuild fetched what the candidate declares, and
// verification still fetches nothing.
func TestProjectImageRoomIsNetworklessForARebuiltImage(t *testing.T) {
	t.Parallel()
	recipe := []byte(`{"commands":[["verify"]],"capture":"none"}`)
	rebuilt, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "owner/repo", RepositoryID: 42, CommitSHA: strings.Repeat("b", 40),
		RecipeDigest:       verify.RecipeDigest(recipe),
		PreparationCommand: []string{"/usr/local/bin/freeside-prepare"},
		BaseImageRef:       domain.ImageRef("ghcr.io/owner/base@sha256:" + strings.Repeat("c", 64)),
		ImageRef:           domain.ImageRef("ghcr.io/owner/project@sha256:" + strings.Repeat("e", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("1", 64), PackageLockSHA256: strings.Repeat("2", 64),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("3", 64)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := newFakeRuntime(t)
	var calls [][]string
	room := newProjectImageRoom(
		"container", rebuilt, runtime,
		verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
		nil, verify.DefaultMaxRoomOutputBytes, DefaultLaunchSize(LaunchVerification),
	)
	if result, err := room.Run(t.Context(), t.TempDir(), []string{"verify"}); err != nil || result.ExitCode != 0 {
		t.Fatalf("Run = %#v, %v", result, err)
	}
	if len(calls) != 2 {
		t.Fatalf("container launches = %d, want preparation and the command", len(calls))
	}
	for _, call := range calls {
		separator := slices.Index(call, "--")
		if separator < 0 || call[separator+1] != string(rebuilt.ImageRef) {
			t.Fatalf("launch does not run the rebuilt image: %q", call)
		}
		options := call[:separator]
		network := slices.Index(options, "--network")
		if network < 0 || options[network+1] != "none" ||
			slices.Index(options[network+1:], "--network") >= 0 {
			t.Errorf("launch is not exactly --network none: %q", call)
		}
		for _, option := range options {
			if option == "--publish" || option == "--dns" || strings.HasPrefix(option, "--network=") {
				t.Errorf("launch carries network option %q: %q", option, call)
			}
		}
	}
}

// TestProjectImageRoomPassesExtraEnvToTheRecipeCommandOnly pins RunEnv:
// each extra entry reaches the recipe command's container as its own
// --env pair after the room's HOME and LC_ALL, and the preparation
// command gets none.
func TestProjectImageRoomPassesExtraEnvToTheRecipeCommandOnly(t *testing.T) {
	t.Parallel()
	runtime := newFakeRuntime(t)
	var calls [][]string
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
		runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
		nil,
		verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	extra := []string{"FREESIDE_VERIFY_BASE_SHA=" + strings.Repeat("e", 40), "GIT_CONFIG_VALUE_0=*"}
	result, err := room.RunEnv(t.Context(), t.TempDir(), []string{"verify"}, extra)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("RunEnv = %#v, %v", result, err)
	}
	if len(calls) != 2 {
		t.Fatalf("run calls = %d, want 2", len(calls))
	}
	envPairs := func(call []string) []string {
		var pairs []string
		for index := 0; index+1 < len(call) && call[index] != "--"; index++ {
			if call[index] == "--env" {
				pairs = append(pairs, call[index+1])
			}
		}
		return pairs
	}
	if got, want := envPairs(calls[0]), []string{"HOME=/tmp/freeside-home", "LC_ALL=C"}; !slices.Equal(got, want) {
		t.Errorf("preparation env = %q, want %q", got, want)
	}
	if got, want := envPairs(calls[1]), append([]string{"HOME=/tmp/freeside-home", "LC_ALL=C"}, extra...); !slices.Equal(got, want) {
		t.Errorf("recipe env = %q, want %q", got, want)
	}
}

// TestProjectImageRoomRefusesUnsafeExtraEnv pins that an entry the room
// can't pass safely, or one that would replace the room's own HOME or
// LC_ALL, refuses the command before any container starts.
func TestProjectImageRoomRefusesUnsafeExtraEnv(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{
		"HOME=/root", "LC_ALL=en_US.UTF-8", "NOEQUALS", "=value", "lower=x",
		"1LEADING_DIGIT=x", "KEY=line\nbreak", "KEY=carriage\rreturn", "KEY=nul\x00byte",
		"--network=host",
	} {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			runtime := newFakeRuntime(t)
			var calls [][]string
			room := newProjectImageRoom(
				"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
				runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
				nil,
				verify.DefaultMaxRoomOutputBytes,
				DefaultLaunchSize(LaunchVerification),
			)
			if _, err := room.RunEnv(t.Context(), t.TempDir(), []string{"verify"}, []string{entry}); err == nil {
				t.Fatalf("RunEnv accepted %q", entry)
			}
			if len(calls) != 0 {
				t.Fatalf("a container started for refused entry %q: %q", entry, calls)
			}
		})
	}
	t.Run("duplicate key", func(t *testing.T) {
		t.Parallel()
		runtime := newFakeRuntime(t)
		var calls [][]string
		room := newProjectImageRoom(
			"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
			runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
			nil,
			verify.DefaultMaxRoomOutputBytes,
			DefaultLaunchSize(LaunchVerification),
		)
		if _, err := room.RunEnv(t.Context(), t.TempDir(), []string{"verify"}, []string{"KEY=a", "KEY=b"}); err == nil {
			t.Fatal("RunEnv accepted a key given twice")
		}
		if len(calls) != 0 {
			t.Fatalf("a container started: %q", calls)
		}
	})
}

// TestProjectImageRoomMountsABuildCacheForTheRecipeCommandOnly pins what a
// seeded command gets on top of a cold one: the cache mount and the two
// variables that name it. The preparation command and every other argument
// are a cold run's.
func TestProjectImageRoomMountsABuildCacheForTheRecipeCommandOnly(t *testing.T) {
	t.Parallel()
	runtime := newFakeRuntime(t)
	var calls [][]string
	room := newProjectImageRoom(
		"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
		runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}, {}, {}}, &calls),
		nil,
		verify.DefaultMaxRoomOutputBytes,
		DefaultLaunchSize(LaunchVerification),
	)
	workspace, cache := t.TempDir(), t.TempDir()
	env := []string{"GIT_CONFIG_VALUE_0=*"}
	if _, err := room.RunEnv(t.Context(), workspace, []string{"verify"}, env); err != nil {
		t.Fatal(err)
	}
	if _, err := room.RunWithBuildCache(t.Context(), workspace, cache, []string{"verify"}, env); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 4 {
		t.Fatalf("run calls = %d, want 4", len(calls))
	}
	// The container identity file and the ownership label differ per call.
	fixed := func(call []string) []string {
		call = slices.Clone(call)
		for i := range call {
			if i > 0 && (call[i-1] == "--cidfile" || call[i-1] == "--label") {
				call[i] = "-"
			}
		}
		return call
	}
	if got, want := fixed(calls[2]), fixed(calls[0]); !slices.Equal(got, want) {
		t.Errorf("seeded preparation = %q, want the cold one's %q", got, want)
	}
	resolved, err := filepath.EvalSymlinks(cache)
	if err != nil {
		t.Fatal(err)
	}
	seed := []string{
		"--volume", resolved + ":/freeside-build-cache",
		"--env", "GOCACHE=/freeside-build-cache/go-build",
		"--env", "GOLANGCI_LINT_CACHE=/freeside-build-cache/golangci-lint",
	}
	cold := fixed(calls[1])
	at := slices.Index(cold, "LC_ALL=C") + 1
	want := slices.Concat(cold[:at], seed, cold[at:])
	if got := fixed(calls[3]); !slices.Equal(got, want) {
		t.Errorf("seeded command = %q, want %q", got, want)
	}
}

// TestProjectImageRoomRefusesAnUnsafeBuildCache pins that a cache directory
// the room can't mount safely, or an entry that would point the toolchain
// elsewhere, refuses the command before any container starts.
func TestProjectImageRoomRefusesAnUnsafeBuildCache(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cache string
		env   []string
	}{
		"empty":                       {cache: ""},
		"relative":                    {cache: "cache"},
		"mount separator":             {cache: dir + ":/etc"},
		"symlink":                     {cache: link},
		"file":                        {cache: file},
		"missing":                     {cache: filepath.Join(dir, "missing")},
		"replaced GOCACHE":            {cache: dir, env: []string{"GOCACHE=/elsewhere"}},
		"replaced golangci cache":     {cache: dir, env: []string{"GOLANGCI_LINT_CACHE=/elsewhere"}},
		"replaced HOME of a cold run": {cache: dir, env: []string{"HOME=/root"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtime := newFakeRuntime(t)
			var calls [][]string
			room := newProjectImageRoom(
				"container", verificationProjectImage(t, []string{"prepare", "--offline"}),
				runtime, verificationRunner(t, runtime, []verify.StepResult{{}, {}}, &calls),
				nil,
				verify.DefaultMaxRoomOutputBytes,
				DefaultLaunchSize(LaunchVerification),
			)
			if _, err := room.RunWithBuildCache(t.Context(), t.TempDir(), tc.cache, []string{"verify"}, tc.env); err == nil {
				t.Error("RunWithBuildCache accepted it")
			}
			if len(calls) != 0 {
				t.Errorf("a container started: %q", calls)
			}
		})
	}
}
