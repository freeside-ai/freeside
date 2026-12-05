package verify

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/repotemplate"
)

// recordingRoom is the scripted in-test room: deterministic canned
// results keyed by the space-joined argv, every run recorded, and an
// optional inspect hook that observes the materialized workspace while
// it still exists (Verify's scratch is removed on return).
type recordingRoom struct {
	results map[string]StepResult
	inspect func(workdir string)
	runs    [][]string
}

func (r *recordingRoom) Run(_ context.Context, workdir string, argv []string) (StepResult, error) {
	r.runs = append(r.runs, argv)
	if r.inspect != nil {
		r.inspect(workdir)
	}
	if res, ok := r.results[strings.Join(argv, " ")]; ok {
		return res, nil
	}
	return StepResult{Output: []byte("ok\n")}, nil
}

type fixtureHeads struct {
	base, head string
}

var candidateRepoTemplates repotemplate.Cache[fixtureHeads]

// verifyFixture is the shared end-to-end fixture: a base repository
// carrying the trusted recipe, a candidate commit, and ready options.
func verifyFixture(t *testing.T, changes map[string]string, changeList []importer.Change) (checkout string, opts Options, room *recordingRoom) {
	t.Helper()
	dir, heads := candidateRepoTemplates.Copy(t, repotemplate.FilesKey(changes), func() (string, fixtureHeads) {
		dir, base := initRepo(t, map[string]string{
			testRecipePath: trustedRecipeBytes,
			"README.md":    "base readme",
		})
		head := commitCandidate(t, dir, base, changes)
		return dir, fixtureHeads{base: base, head: head}
	})
	room = &recordingRoom{}
	return dir, Options{
		HeadSHA:       heads.head,
		BaseSHA:       heads.base,
		InvocationID:  domain.InvocationID("inv-1"),
		RecipeSource:  BaseCommitRecipe(),
		Rooms:         imageRooms(room),
		ScratchParent: t.TempDir(),
		Changes:       changeList,
	}, room
}

// TestVerifyExecutesTrustedRecipeNotWorkspaceCopy is acceptance 1: the
// candidate rewrites the recipe to a trivial pass, yet the executed
// argv is exactly the trusted recipe's, the hostile copy is present in
// the materialized workspace (so it demonstrably existed and was
// ignored), and the divergence is flagged.
func TestVerifyExecutesTrustedRecipeNotWorkspaceCopy(t *testing.T) {
	t.Parallel()
	hostile := `{"commands": [["true"]], "capture": "none"}`
	checkout, opts, room := verifyFixture(
		t,
		map[string]string{testRecipePath: hostile},
		[]importer.Change{{Path: testRecipePath, Kind: importer.ChangeModified, Mode: "100644", Digest: "sha256:aa"}},
	)
	var workspaceRecipe []byte
	room.inspect = func(workdir string) {
		content, err := os.ReadFile(filepath.Join(workdir, filepath.FromSlash(testRecipePath))) //nolint:gosec // G304: test-owned workspace
		if err != nil {
			t.Errorf("read workspace recipe: %v", err)
		}
		workspaceRecipe = content
	}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	wantRuns := [][]string{{"go", "test", "./..."}, {"go", "vet", "./..."}}
	if !reflect.DeepEqual(room.runs, wantRuns) {
		t.Errorf("executed %v, want the trusted recipe's commands %v", room.runs, wantRuns)
	}
	if string(workspaceRecipe) != hostile {
		t.Errorf("workspace recipe = %q, want the hostile candidate copy present but unexecuted", workspaceRecipe)
	}
	if res.RecipeDigest != RecipeDigest([]byte(trustedRecipeBytes)) {
		t.Errorf("result binds recipe digest %s, want the trusted recipe's", res.RecipeDigest)
	}
	var kinds []FindingKind
	for _, f := range res.Findings {
		kinds = append(kinds, f.Kind)
	}
	for _, want := range []FindingKind{FindingRecipeDivergence, FindingVerificationControlPath} {
		found := false
		for _, k := range kinds {
			found = found || k == want
		}
		if !found {
			t.Errorf("findings %v lack %s", kinds, want)
		}
	}
	if res.Outcome != OutcomePassed {
		t.Errorf("outcome = %s, want passed (findings are flags, not failures)", res.Outcome)
	}
}

// TestVerifyMismatchedHeadFailsClosed is acceptance 2's fail-closed
// half: a head the checkout does not hold is a typed error, no command
// runs, and no evidence exists.
func TestVerifyMismatchedHeadFailsClosed(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	opts.HeadSHA = "0123456789abcdef0123456789abcdef01234567"
	res, err := Verify(context.Background(), checkout, opts)
	if !errors.Is(err, ErrHeadMismatch) {
		t.Fatalf("err = %v, want ErrHeadMismatch", err)
	}
	if len(room.runs) != 0 {
		t.Errorf("commands ran despite the head mismatch: %v", room.runs)
	}
	if len(res.Evidence) != 0 || res.Outcome != "" {
		t.Errorf("result %+v carries state despite the failure", res)
	}
}

// TestVerifyFailedCommandFailsFast pins the outcome semantics: a
// non-zero exit fails the verification and later commands do not run.
func TestVerifyFailedCommandFailsFast(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	room.results = map[string]StepResult{
		"go test ./...": {ExitCode: 2, Output: []byte("FAIL\n")},
	}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.Outcome != OutcomeFailed {
		t.Errorf("outcome = %s, want failed", res.Outcome)
	}
	if len(res.Steps) != 1 || len(room.runs) != 1 {
		t.Errorf("steps = %v, runs = %v; want fail-fast after the first command", res.Steps, room.runs)
	}
}

func TestVerifyRecordsAStepsTruncatedOutput(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	room.results = map[string]StepResult{
		"go test ./...": {Output: []byte("tail\n"), Truncated: true},
	}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	rep, err := ParseReport(res.Evidence[0].Content)
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if len(rep.Steps) != 2 || !rep.Steps[0].OutputTruncated || rep.Steps[1].OutputTruncated {
		t.Fatalf("report steps = %+v, want only the first marked truncated", rep.Steps)
	}
	if !bytes.Contains(res.Evidence[1].Content, []byte("tail\nexit 0 (output truncated)\n")) {
		t.Fatalf("transcript does not mark the cut output:\n%s", res.Evidence[1].Content)
	}
}

// TestVerifyRoomFailureFailsClosed: a room that cannot execute at all
// is an infrastructure failure, not a verification outcome.
func TestVerifyRoomFailureFailsClosed(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	opts.Rooms = imageRooms(failingRoom{})
	if _, err := Verify(context.Background(), checkout, opts); err == nil {
		t.Fatal("room failure did not fail Verify")
	}
}

type failingRoom struct{}

// imageRooms supplies one room for the project image, the only class
// the shared fixture's recipe names.
func imageRooms(room Room) map[ExecutionClass]Room {
	return map[ExecutionClass]Room{ClassProjectImage: room}
}

// mixedRecipeBytes names both classes, interleaved, so a test can tell
// which room ran which command.
const mixedRecipeBytes = `{"commands": [` +
	`["go", "test", "./..."], ` +
	`{"argv": ["bash", "scripts/check.sh", "app", "test"], "room": "macos_host"}, ` +
	`["go", "vet", "./..."]` +
	`], "capture": "none"}`

// TestVerifyRunsEachCommandInItsClassRoom pins that the recipe, not the
// caller, chooses each command's room: every command reaches exactly
// its class's room, in recipe order, and each step records the class.
func TestVerifyRunsEachCommandInItsClassRoom(t *testing.T) {
	t.Parallel()
	checkout, opts, image := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	mac := &recordingRoom{}
	opts.RecipeSource = ConfigRecipe([]byte(mixedRecipeBytes))
	opts.Rooms = map[ExecutionClass]Room{ClassProjectImage: image, ClassMacOSHost: mac}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if want := [][]string{{"go", "test", "./..."}, {"go", "vet", "./..."}}; !reflect.DeepEqual(image.runs, want) {
		t.Errorf("project_image room ran %v, want %v", image.runs, want)
	}
	if want := [][]string{{"bash", "scripts/check.sh", "app", "test"}}; !reflect.DeepEqual(mac.runs, want) {
		t.Errorf("macos_host room ran %v, want %v", mac.runs, want)
	}
	wantRooms := []ExecutionClass{ClassProjectImage, ClassMacOSHost, ClassProjectImage}
	if len(res.Steps) != len(wantRooms) {
		t.Fatalf("steps = %v, want %d", res.Steps, len(wantRooms))
	}
	for i, step := range res.Steps {
		if step.Room != wantRooms[i] {
			t.Errorf("step %d room = %q, want %q", i, step.Room, wantRooms[i])
		}
	}
	rep, err := ParseReport(res.Evidence[0].Content)
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if !reflect.DeepEqual(rep.Steps, res.Steps) {
		t.Errorf("report steps = %v, want %v", rep.Steps, res.Steps)
	}
}

// TestVerifyMissingRoomFailsClosed pins that a class with no room stops
// the verification before anything runs: the typed error names the
// class, no room runs (the project image room included, though its
// commands come first), and no Result or evidence is returned.
func TestVerifyMissingRoomFailsClosed(t *testing.T) {
	t.Parallel()
	checkout, opts, image := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	image.inspect = func(string) { t.Error("a workspace was materialized for a recipe with a missing room") }
	opts.RecipeSource = ConfigRecipe([]byte(mixedRecipeBytes))
	res, err := Verify(context.Background(), checkout, opts)
	if !errors.Is(err, ErrRoomUnavailable) {
		t.Fatalf("Verify = %v, want ErrRoomUnavailable", err)
	}
	if !strings.Contains(err.Error(), `"macos_host"`) {
		t.Errorf("error %q does not name the missing class", err)
	}
	if len(image.runs) != 0 {
		t.Errorf("project_image room ran %v before the missing room was found", image.runs)
	}
	if !reflect.DeepEqual(res, Result{}) {
		t.Errorf("Result = %+v, want none", res)
	}
}

func (failingRoom) Run(context.Context, string, []string) (StepResult, error) {
	return StepResult{}, errors.New("room exploded")
}

// TestVerifyInvalidOptions enumerates the fail-loud option boundary.
func TestVerifyInvalidOptions(t *testing.T) {
	t.Parallel()
	checkout, valid, _ := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	cases := []struct {
		name   string
		mutate func(o Options) Options
	}{
		{"short head", func(o Options) Options { o.HeadSHA = "abc123"; return o }},
		{"uppercase head", func(o Options) Options { o.HeadSHA = strings.ToUpper(o.HeadSHA); return o }},
		{"short base", func(o Options) Options { o.BaseSHA = "abc123"; return o }},
		{"empty invocation", func(o Options) Options { o.InvocationID = ""; return o }},
		{"unset recipe source", func(o Options) Options { o.RecipeSource = RecipeSource{}; return o }},
		{"unset scratch parent", func(o Options) Options { o.ScratchParent = ""; return o }},
		{"relative scratch parent", func(o Options) Options { o.ScratchParent = "verify-scratch"; return o }},
		{"unclean scratch parent", func(o Options) Options { o.ScratchParent += "/../x"; return o }},
		{"no rooms", func(o Options) Options { o.Rooms = nil; return o }},
		{"empty rooms", func(o Options) Options { o.Rooms = map[ExecutionClass]Room{}; return o }},
		{"nil room", func(o Options) Options { o.Rooms = imageRooms(nil); return o }},
		{"unknown class room", func(o Options) Options {
			o.Rooms = map[ExecutionClass]Room{ClassProjectImage: &recordingRoom{}, "linux_vm": &recordingRoom{}}
			return o
		}},
		{"absolute recipe path", func(o Options) Options { o.RecipePath = "/etc/recipe"; return o }},
		{"dotdot recipe path", func(o Options) Options { o.RecipePath = "../verify.json"; return o }},
		{"colon recipe path", func(o Options) Options { o.RecipePath = "a:b.json"; return o }},
		{"glob recipe path", func(o Options) Options { o.RecipePath = "recipes/*.json"; return o }},
		{"negative cap", func(o Options) Options { o.Policy.MaxRecipeBytes = -1; return o }},
		{"negative timeout", func(o Options) Options { o.Policy.CommandTimeout = -1; return o }},
		{"bad widening glob", func(o Options) Options {
			o.Policy.ExtraVerificationControlPatterns = []string{"[unclosed"}
			return o
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Verify(context.Background(), checkout, tc.mutate(valid)); !errors.Is(err, ErrInvalidOptions) {
				t.Fatalf("err = %v, want ErrInvalidOptions", err)
			}
		})
	}
}

// TestVerifyReportGolden pins the report and transcript contract shapes
// (acceptance 2's binding half): the account binds the exact head SHA
// and recipe digest. The fixture's SHAs are deterministic (pinned
// dates, identity, and content), so the golden holds real values.
func TestVerifyReportGolden(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(
		t,
		map[string]string{"main.go": "package main\n", "go.mod": "module example.test\n"},
		[]importer.Change{
			{Path: "main.go", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"},
			{Path: "go.mod", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:cc"},
		},
	)
	room.results = map[string]StepResult{
		"go test ./...": {Output: []byte("ok  \texample.test\t0.01s\n")},
		"go vet ./...":  {Output: []byte("")},
	}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(res.Evidence) != 2 {
		t.Fatalf("evidence count = %d, want report and transcript", len(res.Evidence))
	}
	if res.Evidence[0].Artifact.Type != ArtifactTypeVerificationReport ||
		res.Evidence[1].Artifact.Type != ArtifactTypeCommandTranscript {
		t.Fatalf("evidence types = %s, %s", res.Evidence[0].Artifact.Type, res.Evidence[1].Artifact.Type)
	}
	golden.Assert(t, "verify_report", res.Evidence[0].Content)
	golden.Assert(t, "verify_transcript", res.Evidence[1].Content)
	if got := contentDigest(res.Evidence[0].Content); res.Evidence[0].Artifact.Digest != got {
		t.Errorf("report artifact digest %s does not address its content %s", res.Evidence[0].Artifact.Digest, got)
	}
}

// TestRenderArgvQuotesUnsafeTokens enumerates the transcript-rendering
// input space: a shell-safe literal renders bare, but anything that
// could read as more than one element or inject a terminal-control
// sequence (whitespace, a shell metacharacter, a control character, an
// empty token) is quoted, since an argument is an opaque execve token,
// not shell text.
func TestRenderArgvQuotesUnsafeTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"safe literals", []string{"go", "test", "./..."}, "go test ./..."},
		{"safe path and flags", []string{"bash", "scripts/verify.sh", "--fast=1"}, "bash scripts/verify.sh --fast=1"},
		{"whitespace token", []string{"xcodebuild", "-destination", "generic/platform=iOS Simulator"}, `xcodebuild -destination "generic/platform=iOS Simulator"`},
		{"metacharacter token", []string{"grep", "-E", "a|b", "."}, `grep -E "a|b" .`},
		{"control char token", []string{"echo", "a\x1bb"}, `echo "a\x1bb"`},
		{"empty token", []string{"tool", ""}, `tool ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderArgv(tc.argv); got != tc.want {
				t.Fatalf("renderArgv(%q) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestOutcomeValidity(t *testing.T) {
	t.Parallel()
	for _, o := range AllOutcomes {
		if !o.valid() {
			t.Errorf("registered outcome %q reports invalid", o)
		}
	}
	if Outcome("").valid() {
		t.Error("zero outcome reports valid")
	}
}

// TestVerifyTranscriptCapIsHonest pins that hitting the transcript cap
// is recorded on the result and in the report, not silently dropped.
func TestVerifyTranscriptCapIsHonest(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	room.results = map[string]StepResult{
		"go test ./...": {Output: []byte("a long line of test output\n")},
	}
	opts.Policy.MaxTranscriptBytes = 8
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !res.TranscriptTruncated {
		t.Error("transcript hit the cap but TranscriptTruncated is false")
	}
	if !strings.Contains(string(res.Evidence[0].Content), `"transcript_truncated": true`) {
		t.Error("report does not record the transcript truncation")
	}
}

// TestVerifyTranscriptKeepsTheFailingStep pins which end of an over-cap
// transcript survives: a noisy first step must not push a later failing
// step's output and exit line out of the record.
func TestVerifyTranscriptKeepsTheFailingStep(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	const failure = "main.go:1: vet: unreachable code\n"
	room.results = map[string]StepResult{
		"go test ./...": {Output: bytes.Repeat([]byte("=== RUN   TestNoise\n"), 64)},
		"go vet ./...":  {Output: []byte(failure), ExitCode: 1},
	}
	opts.Policy.MaxTranscriptBytes = 256
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.Outcome != OutcomeFailed {
		t.Errorf("outcome = %s, want failed", res.Outcome)
	}
	if !res.TranscriptTruncated {
		t.Error("the flood passed the transcript cap but TranscriptTruncated is false")
	}
	transcript := string(res.Evidence[1].Content)
	if want := "$ go vet ./...\n" + failure + "exit 1\n\n"; !strings.HasSuffix(transcript, want) {
		t.Errorf("transcript lost the failing step; ends %q, want suffix %q", transcript, want)
	}
	if len(transcript) > 256 {
		t.Errorf("transcript is %d bytes, cap 256", len(transcript))
	}
}

// TestVerifyFreshWorkspacePerCommand is the Codex-review (P1)
// regression: an earlier command's candidate code that mutates the
// workspace must not affect a later command, which runs against a fresh
// head checkout. The room mutates the workspace on the first command
// and reads it on the second, asserting the mutation did not carry over
// and the two commands used different workspaces.
func TestVerifyFreshWorkspacePerCommand(t *testing.T) {
	t.Parallel()
	checkout, opts, _ := verifyFixture(t, map[string]string{"src.go": "package main\n"}, nil)
	var firstDir, secondDir, secondContent string
	mutating := &sequencedRoom{onRun: func(n int, workdir string) {
		switch n {
		case 0:
			firstDir = workdir
			// Candidate code rewrites a source file mid-run.
			_ = os.WriteFile(filepath.Join(workdir, "src.go"), []byte("SABOTAGE"), 0o644) //nolint:gosec // G306: test-owned workspace
		case 1:
			secondDir = workdir
			b, _ := os.ReadFile(filepath.Join(workdir, "src.go")) //nolint:gosec // G304: test-owned workspace
			secondContent = string(b)
		}
	}}
	opts.Rooms = imageRooms(mutating)
	if _, err := Verify(context.Background(), checkout, opts); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if secondContent != "package main\n" {
		t.Errorf("second command saw %q, want the pristine head content (mutation carried over)", secondContent)
	}
	if firstDir == "" || secondDir == "" || firstDir == secondDir {
		t.Errorf("commands shared a workspace: first=%q second=%q", firstDir, secondDir)
	}
}

// sequencedRoom invokes onRun(index, workdir) for each command and
// always reports success.
type sequencedRoom struct {
	onRun func(n int, workdir string)
	n     int
}

func (r *sequencedRoom) Run(_ context.Context, workdir string, _ []string) (StepResult, error) {
	r.onRun(r.n, workdir)
	r.n++
	return StepResult{Output: []byte("ok\n")}, nil
}

// TestVerifyBaseMustBeACommit is the Codex-review regression: ls-tree
// accepts any tree-ish, so a 40-hex tree object passed as BaseSHA would
// silently serve as the recipe source while the report claims it as the
// enforced base commit. It must fail closed instead.
func TestVerifyBaseMustBeACommit(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{"main.go": "package main\n"}, nil)
	treeSHA := runGit(t, checkout, "rev-parse", opts.BaseSHA+"^{tree}")
	opts.BaseSHA = treeSHA
	_, err := Verify(context.Background(), checkout, opts)
	if !errors.Is(err, ErrBaseMismatch) {
		t.Fatalf("err = %v, want ErrBaseMismatch", err)
	}
	if len(room.runs) != 0 {
		t.Errorf("commands ran despite the tree-as-base: %v", room.runs)
	}
}

// TestVerifyRejectsSymlinkEntrypoint is the Codex-review regression: a
// recipe entrypoint that is a repo-local symlink is executed by
// following it to its target, so the target (not the lexical link) is
// the real control surface; verification fails closed rather than
// silently flagging only the link.
func TestVerifyRejectsSymlinkEntrypoint(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"scripts/verify.sh": "#!/bin/sh\ntrue\n"})
	if err := os.Symlink("scripts/verify.sh", filepath.Join(dir, "run-check")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+symlink")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})

	room := &recordingRoom{}
	opts := Options{
		HeadSHA: head, BaseSHA: base,
		InvocationID: domain.InvocationID("inv-1"),
		// A config recipe whose entrypoint is the repo-local symlink.
		RecipeSource:  ConfigRecipe([]byte(`{"commands": [["./run-check"]], "capture": "none"}`)),
		Rooms:         imageRooms(room),
		ScratchParent: t.TempDir(),
	}
	_, err := Verify(context.Background(), dir, opts)
	if !errors.Is(err, ErrSymlinkEntrypoint) {
		t.Fatalf("err = %v, want ErrSymlinkEntrypoint", err)
	}
	if len(room.runs) != 0 {
		t.Errorf("commands ran despite the symlink entrypoint: %v", room.runs)
	}
}

// TestVerifyRejectsSymlinkPrefixEntrypoint is the Codex-review
// regression: a recipe entrypoint that traverses a symlinked directory
// prefix (`./run-check/verify.sh` with `run-check` -> `scripts`) runs a
// target the lexical path does not name, so it fails closed like a
// direct symlink entrypoint.
func TestVerifyRejectsSymlinkPrefixEntrypoint(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"scripts/verify.sh": "#!/bin/sh\ntrue\n"})
	if err := os.Symlink("scripts", filepath.Join(dir, "run-check")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+dirlink")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	room := &recordingRoom{}
	opts := Options{
		HeadSHA: head, BaseSHA: base,
		InvocationID:  domain.InvocationID("inv-1"),
		RecipeSource:  ConfigRecipe([]byte(`{"commands": [["./run-check/verify.sh"]], "capture": "none"}`)),
		Rooms:         imageRooms(room),
		ScratchParent: t.TempDir(),
	}
	_, err := Verify(context.Background(), dir, opts)
	if !errors.Is(err, ErrSymlinkEntrypoint) {
		t.Fatalf("err = %v, want ErrSymlinkEntrypoint", err)
	}
	if len(room.runs) != 0 {
		t.Errorf("commands ran despite the symlinked prefix: %v", room.runs)
	}
}

// TestVerifyRejectsShellCommandString is the end-to-end #154
// regression: a candidate change to the script named inside sh -c can
// no longer evade the verification-control-path account because the
// trusted recipe fails closed before any command runs.
func TestVerifyRejectsShellCommandString(t *testing.T) {
	t.Parallel()
	checkout, opts, room := verifyFixture(t, map[string]string{
		"scripts/verify.sh": "#!/bin/sh\ntrue\n",
	}, []importer.Change{changed("scripts/verify.sh")})
	opts.RecipeSource = ConfigRecipe([]byte(`{"commands": [["sh", "-c", "./scripts/verify.sh --fast"]], "capture": "none"}`))

	_, err := Verify(context.Background(), checkout, opts)
	if !errors.Is(err, ErrRecipeInvalid) {
		t.Fatalf("err = %v, want ErrRecipeInvalid", err)
	}
	if len(room.runs) != 0 {
		t.Errorf("commands ran despite the invalid shell recipe: %v", room.runs)
	}
}

// TestVerifyOperandWithSymlinkPrefixNotEntrypoint is #149 acceptance 1:
// a multi-word argv operand that merely contains a slash
// (`xcodebuild -destination "generic/platform=iOS Simulator"`) is not a
// repo path, so even when the repo carries a top-level `generic`
// symlink whose name the operand's first segment shares, verification
// does not trip the symlink-entrypoint guard and does not flag the
// operand as a verification-control surface. The whitespace in the
// operand is what distinguishes it from a real entrypoint like
// `run-check/verify.sh` (TestVerifyRejectsSymlinkPrefixEntrypoint),
// which stays guarded.
func TestVerifyOperandWithSymlinkPrefixNotEntrypoint(t *testing.T) {
	t.Parallel()
	dir, _ := initRepo(t, map[string]string{"scripts/verify.sh": "#!/bin/sh\ntrue\n"})
	if err := os.Symlink("scripts", filepath.Join(dir, "generic")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "base+generic-symlink")
	base := runGit(t, dir, "rev-parse", "HEAD")
	head := commitCandidate(t, dir, base, map[string]string{"main.go": "package main\n"})
	room := &recordingRoom{}
	operand := "generic/platform=iOS Simulator"
	opts := Options{
		HeadSHA: head, BaseSHA: base,
		InvocationID:  domain.InvocationID("inv-1"),
		RecipeSource:  ConfigRecipe([]byte(`{"commands": [["xcodebuild", "-destination", "generic/platform=iOS Simulator"]], "capture": "none"}`)),
		Rooms:         imageRooms(room),
		ScratchParent: t.TempDir(),
		// A candidate change at the operand path proves the operand is
		// not treated as a verification-control entrypoint.
		Changes: []importer.Change{changed(operand)},
	}
	res, err := Verify(context.Background(), dir, opts)
	if err != nil {
		t.Fatalf("Verify: %v (want no error; the operand is not a symlink entrypoint)", err)
	}
	if len(room.runs) != 1 {
		t.Errorf("command did not run: runs = %v", room.runs)
	}
	for _, f := range res.Findings {
		if f.Kind == FindingVerificationControlPath && f.Path == operand {
			t.Errorf("operand %q flagged as verification-control path: %+v", operand, f)
		}
	}
}

// TestVerifySkipsCommandsNoChangeCanAffect pins the skip end to end: with
// a daemon-only change, the app command reaches no room (none is supplied
// for its class, and none is needed), keeps its place in the report with
// its proof, and the transcript says it didn't run. The report golden
// pins the new step shape, and the report parses back unchanged.
func TestVerifySkipsCommandsNoChangeCanAffect(t *testing.T) {
	t.Parallel()
	changes := []importer.Change{{Path: "daemon/main.go", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"}}
	checkout, opts, image := verifyFixture(t, map[string]string{"daemon/main.go": "package main\n"}, changes)
	opts.RecipeSource = ConfigRecipe([]byte(rulesRecipeBytes))
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if want := [][]string{{"bash", "scripts/check.sh", "docs"}, {"go", "test", "./..."}}; !reflect.DeepEqual(image.runs, want) {
		t.Errorf("project_image room ran %v, want %v", image.runs, want)
	}
	if res.Outcome != OutcomePassed {
		t.Errorf("outcome = %s, want passed", res.Outcome)
	}
	if len(res.Steps) != 3 || res.Steps[0].NotApplicable != nil || res.Steps[1].NotApplicable != nil {
		t.Fatalf("steps = %+v, want two run and the app command last", res.Steps)
	}
	skipped := res.Steps[2]
	want := Step{
		Argv: []string{"bash", "scripts/check.sh", "app", "test"}, Room: ClassMacOSHost,
		NotApplicable: mustParseRecipe(t, rulesRecipeBytes).Skips(changes)[2],
	}
	if !reflect.DeepEqual(skipped, want) {
		t.Errorf("skipped step = %+v, want %+v", skipped, want)
	}
	golden.Assert(t, "verify_report_not_applicable", res.Evidence[0].Content)
	if !bytes.Contains(res.Evidence[1].Content, []byte("$ bash scripts/check.sh app test\nnot run: no changed path can affect it\n")) {
		t.Errorf("transcript does not say the app command didn't run:\n%s", res.Evidence[1].Content)
	}
	rep, err := ParseReport(res.Evidence[0].Content)
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if !reflect.DeepEqual(rep.Steps, res.Steps) {
		t.Errorf("report steps = %+v, want %+v", rep.Steps, res.Steps)
	}
}

// TestVerifyFailureAfterSkipFails pins that a skip never masks a failure:
// with an app-only change the daemon command is skipped, and the app
// command that runs after it and exits nonzero fails the verification.
func TestVerifyFailureAfterSkipFails(t *testing.T) {
	t.Parallel()
	changes := []importer.Change{{Path: "app/View.swift", Kind: importer.ChangeAdded, Mode: "100644", Digest: "sha256:bb"}}
	checkout, opts, image := verifyFixture(t, map[string]string{"app/View.swift": "struct V {}\n"}, changes)
	mac := &recordingRoom{results: map[string]StepResult{
		"bash scripts/check.sh app test": {ExitCode: 1, Output: []byte("FAIL\n")},
	}}
	opts.RecipeSource = ConfigRecipe([]byte(rulesRecipeBytes))
	opts.Rooms = map[ExecutionClass]Room{ClassProjectImage: image, ClassMacOSHost: mac}
	res, err := Verify(context.Background(), checkout, opts)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if res.Outcome != OutcomeFailed {
		t.Errorf("outcome = %s, want failed", res.Outcome)
	}
	if want := [][]string{{"bash", "scripts/check.sh", "docs"}}; !reflect.DeepEqual(image.runs, want) {
		t.Errorf("project_image room ran %v, want %v", image.runs, want)
	}
	if len(res.Steps) != 3 || res.Steps[1].NotApplicable == nil || res.Steps[2].ExitCode != 1 {
		t.Errorf("steps = %+v, want docs run, daemon skipped, app failed", res.Steps)
	}
}

// mustParseRecipe parses a test recipe or fails the test.
func mustParseRecipe(t *testing.T, raw string) Recipe {
	t.Helper()
	r, err := ParseRecipe([]byte(raw))
	if err != nil {
		t.Fatalf("ParseRecipe: %v", err)
	}
	return r
}
