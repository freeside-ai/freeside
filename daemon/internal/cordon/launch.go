package cordon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

var ErrUncordonedClass = errors.New("cordon: the backend has no rule file for an uncordoned class")

const InputFilesVariable = "FREESIDE_INPUT_FILES"

type EndedBy string

const (
	EndedByExited   EndedBy = "exited"
	EndedByCanceled EndedBy = "canceled"
	EndedByStalled  EndedBy = "stalled"
	EndedByLost     EndedBy = "lost"
)

var AllEndedBy = []EndedBy{EndedByExited, EndedByCanceled, EndedByStalled, EndedByLost}

func (e EndedBy) valid() bool {
	switch e {
	case EndedByExited, EndedByCanceled, EndedByStalled, EndedByLost:
		return true
	default:
		return false
	}
}

type Seeder interface {
	FetchBaseWorktree(ctx context.Context, repo, baseRef, baseSHA, dir string) error
}

type LaunchRequest struct {
	Class            domain.RunnerBackendClass
	RunID            string
	Repository       string
	BaseRef          string
	BaseSHA          string
	Prompt           []byte
	HostInstructions runnerio.VendorInstructions
	Args             []string
	Token            runnerio.SetupToken
	RequireProof     bool
	Seeder           Seeder
	Inputs           []runnerio.InputFile
	InputBlobs       runnerio.InputBlobSource
	AskUsage         bool
}

type LaunchResult struct {
	ExitCode       int
	EndedBy        EndedBy
	TranscriptPath string
	StderrPath     string
	Configuration  domain.Digest
	Writer         *runnerio.ACPWriterEvidence
}

type BlockedError struct {
	RunID   string
	EndedBy EndedBy
	Err     error
}

func (e *BlockedError) Error() string {
	if e.EndedBy == "" {
		return fmt.Sprintf("cordon: launch %s is blocked: %v", e.RunID, e.Err)
	}
	return fmt.Sprintf("cordon: launch %s is blocked after it %s: %v", e.RunID, e.EndedBy, e.Err)
}

func (e *BlockedError) Unwrap() error { return e.Err }

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func plainRunID(runID string) bool {
	return runIDPattern.MatchString(runID) && !strings.Contains(runID, "..")
}

func ValidRunID(runID string) bool { return plainRunID(runID) }

type layout struct {
	runRoot, worktree, config, tmp, miseState, tools    string
	ctl, rules, tag, control, transcript, stderr        string
	ended, exportRecord, request, claim, cancel         string
	prompt, supervisorStderr                            string
	messages, inputClosed, acpResult, acpWriterResult   string
	writerScope, withheld                               string
	dir, export, given, instructions, inputs, checkout  string
	simulator, baseline, simulatorEnd, held, deviceHold string
	codexHome, codexAuth, codexSchema, codexCatalog     string
	agyHome, agyGemini, agySettings, agySnapshot        string
}

func layoutFor(runsRoot, runID string) layout {
	dir := filepath.Join(runsRoot, runID)
	runRoot, ctl := filepath.Join(dir, "run"), filepath.Join(dir, "ctl")
	simulator := simulatorRecords(runsRoot, runID)
	return layout{
		runRoot: runRoot, worktree: filepath.Join(runRoot, "worktree"),
		config: filepath.Join(runRoot, "config"), tmp: filepath.Join(runRoot, "tmp"),
		miseState: filepath.Join(runRoot, "mise-state"), tools: filepath.Join(runRoot, "tools"), ctl: ctl,
		rules: filepath.Join(ctl, "rules.sb"), tag: filepath.Join(ctl, "tag"),
		control: filepath.Join(ctl, "control"), transcript: filepath.Join(ctl, "transcript"),
		stderr: filepath.Join(ctl, "stderr"), ended: filepath.Join(ctl, "ended.json"),
		exportRecord: filepath.Join(ctl, "export.json"), request: filepath.Join(ctl, "request.json"),
		claim: filepath.Join(ctl, "supervisor.json"), cancel: filepath.Join(ctl, "cancel.json"),
		prompt: filepath.Join(ctl, "prompt"), supervisorStderr: filepath.Join(ctl, "supervisor.stderr"),
		messages: filepath.Join(ctl, "messages"), inputClosed: filepath.Join(ctl, "input-closed.json"),
		acpResult: filepath.Join(ctl, "acp-result.json"), acpWriterResult: filepath.Join(ctl, "acp-writer-result.json"),
		writerScope: filepath.Join(ctl, "writer-scope.json"), withheld: filepath.Join(dir, "withheld"),
		dir: dir, export: filepath.Join(dir, "export"),
		given: filepath.Join(dir, "given"), instructions: filepath.Join(dir, "given", instructionsFile),
		inputs: filepath.Join(dir, "given", "inputs"), checkout: filepath.Join(dir, "given", "checkout"),
		simulator: simulator, baseline: filepath.Join(simulator, "baseline.json"),
		simulatorEnd: filepath.Join(simulator, "ended.json"),
		held:         filepath.Join(ctl, "held.json"), deviceHold: filepath.Join(ctl, "device-hold.json"),
		codexHome: filepath.Join(runRoot, "codex-home"), codexAuth: filepath.Join(dir, "given", "auth.json"),
		codexSchema: filepath.Join(dir, "given", "review-schema.json"), codexCatalog: filepath.Join(dir, "given", "codex-models.json"),
		agyHome: filepath.Join(runRoot, "antigravity-home"), agyGemini: filepath.Join(runRoot, "antigravity-home", ".gemini"),
		agySettings: filepath.Join(dir, "given", "agy-settings.json"), agySnapshot: filepath.Join(dir, "given", "antigravity"),
	}
}

func launchEnv(cfg Config, l layout) []string {
	pathEntries := make([]string, 0, len(cfg.Path)+1)
	pathEntries = append(pathEntries, l.tools)
	pathEntries = append(pathEntries, cfg.Path...)
	return []string{
		"HOME=" + cfg.Home,
		"PATH=" + strings.Join(pathEntries, ":"),
		"TMPDIR=" + l.tmp,
		"CLAUDE_CONFIG_DIR=" + l.config,
		"MISE_STATE_DIR=" + l.miseState,
		"DISABLE_AUTOUPDATER=1",
		"DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	}
}

const tokenFD = 3

func agentEnv(cfg Config, l layout) []string {
	return append(launchEnv(cfg, l),
		fmt.Sprintf("CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=%d", tokenFD),
		InputFilesVariable+"="+l.inputs)
}

func foregroundCheckEnv(cfg Config, l layout) []string {
	return append(agentEnv(cfg, l),
		"BASH_MAX_TIMEOUT_MS=3600000",
		"BASH_DEFAULT_TIMEOUT_MS=600000")
}

const sandboxExec = "/usr/bin/sandbox-exec"

const canaryProgram = "/bin/cat"

func confinedArgv(cfg Config, l layout, program string, args ...string) []string {
	argv := append([]string{sandboxExec, "-f", l.rules}, sandboxParams(cfg, l.runRoot, l.given, l.tag)...)
	return append(append(argv, "--", program), args...)
}

var cliSettings = []string{
	"--settings",
	`{"sandbox":{"enabled":false},"attribution":{"commit":"","pr":""},"enabledPlugins":{` +
		`"cc-plugin-agents-md@builtin":false,"cc-plugin-buddy@builtin":false,` +
		`"cc-plugin-claude-test@builtin":false,"cc-plugin-diff@builtin":false,` +
		`"cc-plugin-easel@builtin":false,"cc-plugin-example-prompts@builtin":false,` +
		`"cc-plugin-hipaa-default@builtin":false,"cc-plugin-keep-awake@builtin":false,` +
		`"cc-plugin-mermaid@builtin":false,"cc-plugin-mods-guide@builtin":false,` +
		`"cc-plugin-plan@builtin":false,"cc-plugin-plugin-authoring@builtin":false,` +
		`"cc-plugin-privacy@builtin":false,"cc-plugin-promos@builtin":false,` +
		`"cc-plugin-responsive-mode@builtin":false,"cc-plugin-sec-default@builtin":false,` +
		`"cc-plugin-telemetry@builtin":false,"cc-plugin-terminal-progress@builtin":false,` +
		`"cc-plugin-tips@builtin":false,"cc-plugin-title-mark@builtin":false,` +
		`"cc-plugin-verbs@builtin":false,"cc-plugin-you-should-know@builtin":false}}`,
}

var cliInput = []string{"--input-format", "stream-json"}

func AgentArgs(instructions string, args []string) []string {
	fixed := append(append(slices.Clone(cliSettings), cliInput...), cliInstructions, instructions)
	return append(fixed, args...)
}

func (b *Backend) Launch(ctx context.Context, req LaunchRequest) (LaunchResult, error) {
	if err := req.validate(); err != nil {
		return LaunchResult{}, err
	}
	if err := b.classRefusal(req.Class); err != nil {
		return LaunchResult{}, err
	}
	if err := b.approvalRefusal(b.class); err != nil {
		return LaunchResult{}, err
	}
	if err := b.askBeforeJob(ctx, req.RequireProof); err != nil {
		return LaunchResult{}, err
	}
	l, err := b.claimLaunch(req.RunID)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := stageInputs(ctx, l.inputs, req.Inputs, req.InputBlobs); err != nil {
		return LaunchResult{}, err
	}
	if err := b.seed(ctx, req.Seeder, req.Repository, req.BaseRef, req.BaseSHA, l); err != nil {
		return LaunchResult{}, err
	}
	instructions, err := b.giveInstructions(l, req.HostInstructions)
	if err != nil {
		return LaunchResult{}, err
	}
	if err := writeExclusive(l.prompt, req.Prompt); err != nil {
		return LaunchResult{}, err
	}
	if err := os.Mkdir(l.messages, 0o700); err != nil {
		return LaunchResult{}, fmt.Errorf("cordon: create the inbox: %w", err)
	}
	sim, simEnv := b.simulatorPart(req.RunID)
	env := append(foregroundCheckEnv(b.cfg, l), simEnv...)
	if req.AskUsage {
		env = append(env, usageOAuthScopes)
	}
	if err := b.startRefusal(ctx); err != nil {
		return LaunchResult{}, err
	}
	token := req.Token.Reveal()
	defer clear(token)
	return b.supervise(ctx, l, supervisorRequest{
		RunID: req.RunID, Repository: req.Repository, BaseRef: req.BaseRef, BaseSHA: req.BaseSHA,
		Program: supervisedProcess{
			Argv: b.programArgv(l, b.cfg.AgentCLI, AgentArgs(instructions, req.Args)...),
			Dir:  l.worktree,
			Env:  env,
		},
		Kind:      kindWriter,
		Simulator: sim,
		AskUsage:  req.AskUsage,
	}, token)
}

func (b *Backend) classRefusal(class domain.RunnerBackendClass) error {
	if class == b.class {
		return nil
	}
	if class.Uncordoned() {
		return fmt.Errorf("runner class %q: %w", class, ErrUncordonedClass)
	}
	return fmt.Errorf("cordon: a %s backend can't launch runner class %q", b.class, class)
}

func (b *Backend) simulatorPart(runID string) (*simulatorRequest, []string) {
	if !b.class.NeedsSimulator() {
		return nil, nil
	}
	sim := &simulatorRequest{Prefix: simulatorPrefix(runID), Env: simctlEnv(b.cfg)}
	return sim, []string{SimulatorPrefixVariable + "=" + sim.Prefix}
}

func (r LaunchRequest) validate() error {
	if !r.Class.RunsUnderCordon() {
		return fmt.Errorf("cordon: runner class %q doesn't run under the cordon", r.Class)
	}
	if !plainRunID(r.RunID) {
		return fmt.Errorf("cordon: run id %q must be one plain path component", r.RunID)
	}
	if r.Repository == "" || r.BaseRef == "" || r.BaseSHA == "" {
		return errors.New("cordon: a launch needs its repository, base ref, and base commit")
	}
	if err := validateAgentArgs(r.Args); err != nil {
		return err
	}
	if err := runnerio.ValidateClaudeHostInstructions(r.HostInstructions); err != nil {
		return fmt.Errorf("cordon: a launch's host instructions: %w", err)
	}
	if !utf8.Valid(r.Prompt) {
		return errors.New("cordon: a launch's prompt must be UTF-8")
	}
	token := r.Token.Reveal()
	defer clear(token)
	if len(token) == 0 {
		return errors.New("cordon: a launch needs the identity's setup token")
	}
	return validateInputs(r.Inputs, r.InputBlobs)
}

func validateAgentArgs(args []string) error {
	for _, arg := range args {
		for _, fixed := range []string{cliSettings[0], cliInput[0]} {
			if arg == fixed || strings.HasPrefix(arg, fixed+"=") {
				return fmt.Errorf("cordon: a launch fixes the agent CLI's %s itself", fixed)
			}
		}
		if setsSystemPrompt(arg) {
			return errors.New("cordon: a launch gives the agent CLI its instructions itself, and its arguments set a system prompt")
		}
	}
	return nil
}

func (b *Backend) probeBeforeJob(ctx context.Context) error {
	suite := b.suite.Load()
	if suite == nil {
		return failure("declaration", "no conformance suite is attached to the backend")
	}
	return suite.ProbeBeforeJob(ctx)
}

func (b *Backend) askBeforeJob(ctx context.Context, requireProof bool) error {
	if requireProof {
		return b.probeBeforeJob(ctx)
	}
	if err := b.checkLaunchPins(ctx); err != nil {
		return err
	}
	return b.programRefusal(ctx)
}

func (b *Backend) startRefusal(ctx context.Context) error {
	if err := b.approvalRefusal(b.class); err != nil {
		return err
	}
	return b.checkLaunchPins(ctx)
}

func (b *Backend) checkLaunchPins(ctx context.Context) error {
	err := b.pinRefusal()
	if err != nil {
		if suite := b.suite.Load(); suite != nil {
			return suite.withdrawFailedProbe(ctx, err)
		}
	}
	return err
}

func (b *Backend) claimLaunch(runID string) (layout, error) {
	return b.claimLaunchUnder(runID, func(layout) []byte { return b.rules })
}

func (b *Backend) claimLaunchUnder(runID string, rules func(layout) []byte) (layout, error) {
	if err := b.attached(); err != nil {
		return layout{}, err
	}
	if _, err := b.newHost(); err != nil {
		return layout{}, err
	}
	l := layoutFor(b.cfg.RunsRoot, runID)
	return l, b.prepare(l, rules(l))
}

func (b *Backend) prepare(l layout, rules []byte) (err error) {
	if err := os.MkdirAll(b.cfg.RunsRoot, 0o700); err != nil {
		return fmt.Errorf("cordon: create runs root: %w", err)
	}
	if err := os.Mkdir(l.dir, 0o700); err != nil {
		return fmt.Errorf("cordon: claim launch directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(l.dir)
		}
	}()
	for _, dir := range []string{l.runRoot, l.config, l.tmp, l.miseState, l.tools, l.ctl, l.given, l.inputs} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("cordon: create %s: %w", dir, err)
		}
	}
	if err := b.writeCommitPlanTool(l); err != nil {
		return err
	}
	files := []struct {
		path string
		body []byte
	}{{l.rules, rules}, {l.tag, nil}, {l.control, nil}}
	for _, f := range files {
		if err := writeExclusive(f.path, f.body); err != nil {
			return err
		}
	}
	return nil
}

func (b *Backend) seed(ctx context.Context, override Seeder, repository, baseRef, baseSHA string, l layout) error {
	seeder := b.seeder
	if override != nil {
		seeder = override
	}
	if err := seeder.FetchBaseWorktree(ctx, repository, baseRef, baseSHA, l.worktree); err != nil {
		return fmt.Errorf("cordon: seed worktree: %w", err)
	}
	if err := os.Mkdir(filepath.Join(l.worktree, export.EvidenceWorkspaceDir), 0o700); err != nil {
		return fmt.Errorf("cordon: create the evidence directory: %w", err)
	}
	return excludeReservedPaths(l.worktree)
}

func excludeReservedPaths(worktree string) error {
	gitDir := filepath.Join(worktree, ".git")
	info, err := os.Lstat(gitDir)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cordon: inspect the seeded .git: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(gitDir, "info"), 0o700); err != nil {
		return fmt.Errorf("cordon: create .git/info: %w", err)
	}
	exclude := filepath.Join(gitDir, "info", "exclude")
	f, err := os.OpenFile(exclude, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // G304: the daemon's own seed
	if err != nil {
		return fmt.Errorf("cordon: open %s: %w", exclude, err)
	}
	_, err = fmt.Fprintf(f, "\n/%s/\n/%s\n", export.EvidenceWorkspaceDir, export.CommitPlanFilename)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("cordon: write %s: %w", exclude, err)
	}
	return nil
}

func writeExclusive(path string, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: a path in the launch's own control directory
	if err != nil {
		return fmt.Errorf("cordon: create %s: %w", path, err)
	}
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("cordon: write %s: %w", path, err)
	}
	return nil
}

func (b *Backend) writeCommitPlanTool(l layout) error {
	program := filepath.Join(l.tools, "freesided")
	if err := stageProbe(b.daemonPath, b.daemonDigest, program); err != nil {
		return fmt.Errorf("cordon: copy the commit-plan command: %w", err)
	}
	return writeCommitPlanShim(l.tools, program)
}

func writeCommitPlanShim(toolsDir, daemonPath string) error {
	path := filepath.Join(toolsDir, "freeside-commit-plan")
	body := fmt.Sprintf("#!/bin/sh\nexec %s commit-plan \"$@\"\n", shellSingleQuote(daemonPath))
	syscall.ForkLock.RLock()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700) //nolint:gosec // G302,G304: executable shim inside the launch's own tools directory
	if err != nil {
		syscall.ForkLock.RUnlock()
		return fmt.Errorf("cordon: create %s: %w", path, err)
	}
	_, err = io.WriteString(f, body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return fmt.Errorf("cordon: write %s: %w", path, err)
	}
	return nil
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func awaitMember(ctx context.Context, host hostProcesses, target proofTarget, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		isMember, err := host.member(target.canary, target)
		if err != nil {
			return fmt.Errorf("%w: query the canary %d: %w", ErrRunEndUnproven, target.canary, err)
		}
		if isMember {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: the canary %d never read as a member: %w", ErrRunEndUnproven, target.canary, ctx.Err())
		case <-time.After(proofPollInterval):
		}
	}
}

type waitResult struct {
	exitCode int
	err      error
}

type limits struct {
	stall, endGrace, endProof time.Duration
}

func watch(ctx context.Context, lim limits, agent process, activity *activity) (EndedBy, int, error) {
	exited := make(chan waitResult, 1)
	go func() {
		code, err := agent.wait()
		exited <- waitResult{code, err}
	}()
	stall := time.NewTimer(lim.stall)
	defer stall.Stop()
	for {
		select {
		case r := <-exited:
			return EndedByExited, r.exitCode, r.err
		case <-ctx.Done():
			r := stop(lim, agent, exited)
			return EndedByCanceled, r.exitCode, r.err
		case <-stall.C:
			if idle := time.Since(activity.last()); idle < lim.stall {
				stall.Reset(lim.stall - idle)
				continue
			}
			r := stop(lim, agent, exited)
			return EndedByStalled, r.exitCode, r.err
		}
	}
}

func stop(lim limits, agent process, exited <-chan waitResult) waitResult {
	_ = agent.signalGroup(syscall.SIGTERM)
	select {
	case r := <-exited:
		return r
	case <-time.After(lim.endGrace):
	}
	_ = agent.signalGroup(syscall.SIGKILL)
	select {
	case r := <-exited:
		return r
	case <-time.After(lim.endProof):
		return waitResult{exitCode: -1}
	}
}

type activity struct {
	mu       sync.Mutex
	lastByte time.Time
	writeErr error
}

func newActivity() *activity {
	return &activity{lastByte: time.Now()}
}

func (a *activity) to(w io.Writer) io.Writer { return activityStream{a: a, w: w} }

type activityStream struct {
	a *activity
	w io.Writer
}

func (s activityStream) Write(p []byte) (int, error) {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	if len(p) > 0 {
		s.a.lastByte = time.Now()
	}
	if s.a.writeErr == nil {
		_, s.a.writeErr = s.w.Write(p)
	}
	return len(p), nil
}

func (a *activity) marking(w io.Writer) io.Writer { return markingStream{a: a, w: w} }

type markingStream struct {
	a *activity
	w io.Writer
}

func (s markingStream) Write(p []byte) (int, error) {
	if len(p) > 0 {
		s.a.mu.Lock()
		s.a.lastByte = time.Now()
		s.a.mu.Unlock()
	}
	return s.w.Write(p)
}

func (a *activity) last() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastByte
}

func (a *activity) err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writeErr
}
