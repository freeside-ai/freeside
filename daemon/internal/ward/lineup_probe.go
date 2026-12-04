package ward

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

// The lineup probe (#2208) makes one bounded provider call through an image
// a lineup line launches, with that line's model and effort, so a model the
// pinned CLI or the subscription refuses, or an effort the model refuses,
// fails before a run spends anything. It runs the same CLI flags the launch
// does, under provider-only egress, and returns what the CLI printed; the
// caller judges it with JudgeLineupProbe.
//
// The credential reaches the container the way every other host-to-guest
// byte does, through CopyIntoContainer into the container's own root
// filesystem, and the command removes it before the probe's output is
// written: the Claude command reads the token into a shell variable and
// deletes the staged copy before the CLI runs, and the Codex command deletes
// CODEX_HOME, auth.json with it, as soon as the CLI exits. The root
// filesystem is exported only when the container stopped on its own, into a
// private directory removed before the probe returns, and an export that
// still holds either path is refused.
//
// The two copy targets sit at the root, whose parent always exists: the
// host copies in as soon as the container starts, before its script can
// create anything, as the enrollment seeder's /credential-input does.
const (
	lineupProbeRoot      = "/var/lib/freeside/lineup-probe"
	lineupProbeStageDir  = "/lineup-probe-stage"
	lineupProbeReadyDir  = "/lineup-probe-ready"
	lineupProbeOutDir    = lineupProbeRoot + "/out"
	lineupProbeCredName  = "credential"
	lineupProbeVersion   = lineupProbeOutDir + "/version"
	lineupProbeStdout    = lineupProbeOutDir + "/stdout"
	lineupProbeStderr    = lineupProbeOutDir + "/stderr"
	lineupProbeStatus    = lineupProbeOutDir + "/status"
	lineupProbeOutputCap = 64 << 10
	// lineupProbeInitializeOutputCap bounds an initialize probe's outputs.
	// The CLI's answer lists its commands and agents beside its models, about
	// 23 KiB under --safe-mode and twice that without, so it gets room to grow.
	lineupProbeInitializeOutputCap = 1 << 20
	// lineupProbeReadyTicks bounds, in one-second ticks, the container's wait
	// for the host's two copies. lineupProbeTimeout bounds the whole run from
	// start to stop: the copies, --version, and one provider call, whose
	// refusal arrives in about a second and whose answer at a high effort
	// can take most of a minute.
	lineupProbeReadyTicks = 60
	lineupProbeTimeout    = 4 * time.Minute
	// lineupProbeExportTimeout bounds the export, which runs detached from
	// the caller's cancellation for the reason readCredProof gives: a
	// container CLI killed inside an export leaves its temporary archive
	// behind. Apple container 1.1.0 builds the whole archive before it
	// writes a byte, and on a loaded host that took up to 213 seconds for
	// the agent image's 766 MB rootfs (#3718), so the budget is a little
	// over twice that. The enrollment lease covers it.
	lineupProbeExportTimeout = 8 * time.Minute
	// lineupProbeExportStalled leads the error of an export that ran out of
	// lineupProbeExportTimeout. It is fixed text, so it carries no runtime
	// output.
	lineupProbeExportStalled = "the lineup probe's export ran out of its 8-minute budget: Apple container's API server " +
		"builds the whole archive before it writes, and a heavily loaded host slows that down; " +
		"run the command again once the host is less busy, and if it fails again, " +
		"run `container system stop`, then `container system start`, which stops every container on this host"
	// lineupProbeReapAttempts bounds teardown's tries at removing the probe
	// container, lineupProbeReapRetryDelay apart, all inside the teardown
	// budget. While a runtime is still building an export, inspect can time
	// out after 38 to 109 seconds, so a retry helps only once that build
	// ends; the export budget is the fix, and the retry a fallback (#3718).
	lineupProbeReapAttempts   = 3
	lineupProbeReapRetryDelay = 5 * time.Second
	// lineupProbeCodexExpiryFloor is the least access-token lifetime a Codex
	// probe starts with. The probe never refreshes, so a token that could
	// expire inside the call is renewed by the operator first.
	lineupProbeCodexExpiryFloor = 10 * time.Minute
	// LineupProbePrompt is the probe's one message.
	LineupProbePrompt = "Reply with the single word OK."
	// lineupProbeInitializeRequest is the one stdin line of an initialize
	// probe: the control protocol's initialize request, which the CLI answers
	// with its models, among other things, without running a turn. The CLI
	// still contacts the provider while it starts.
	lineupProbeInitializeRequest = `{"type":"control_request","request_id":"` + lineupProbeInitializeRequestID +
		`","request":{"subtype":"initialize"}}`
	lineupProbeInitializeRequestID = "freeside-model-discovery"
	// lineupProbeInput is the pipe a Codex initialize probe feeds the
	// app-server through. It sits outside the output directory and both
	// forbidden paths, so the export never carries it as an output.
	lineupProbeInput = lineupProbeRoot + "/input"
	// lineupProbeCodexInitializeRequest and lineupProbeCodexInitialized open
	// a Codex initialize probe's app-server session; model/list requests
	// follow, built by jq from the page number and the last cursor.
	lineupProbeCodexInitializeRequest = `{"id":1,"method":"initialize","params":{"clientInfo":` +
		`{"name":"` + lineupProbeInitializeRequestID + `","version":"1"}}}`
	lineupProbeCodexInitialized = `{"method":"initialized"}`
	// lineupProbeCodexPageLimit is each model/list page's size, and
	// lineupProbeCodexMaxPages the most pages a probe asks for; a list that
	// still has a cursor after them is refused as incomplete. The first page
	// is request id 2, after initialize's 1.
	lineupProbeCodexPageLimit = 100
	lineupProbeCodexMaxPages  = 8
	// lineupProbeCodexAnswerTicks bounds, in one-second ticks, the whole wait
	// for the app-server's answers, and lineupProbeCodexExitTicks the wait for
	// it to exit once its input closes, after which it is killed. With the
	// ready wait both stay inside lineupProbeTimeout, so the script, not the
	// host, ends a slow session and still records the app-server's status.
	lineupProbeCodexAnswerTicks = 120
	lineupProbeCodexExitTicks   = 10
)

// LineupProbeCredential is the credential one probe container reads. Build
// it with SetupTokenProbeCredential or ReviewSnapshotProbeCredential; the zero
// value is refused.
type LineupProbeCredential struct {
	mode CodexAuthMode
	body []byte
	home *ReviewHome
	hold *cliHeldHomeLease
}

// SetupTokenProbeCredential wraps the Claude setup token a writer or a
// Claude reviewer launches with.
func SetupTokenProbeCredential(token SetupToken) LineupProbeCredential {
	return LineupProbeCredential{mode: CodexAuthSetupToken, body: token.Reveal()}
}

// ReviewSnapshotProbeCredential reads a reviewer's auth snapshot from its
// private input root and derives the container-facing credential the review
// lifecycle would seed: the setup token for a Claude reviewer, or the Codex
// auth.json without its refresh token. A Codex access token that expires
// within lineupProbeCodexExpiryFloor of now is refused, because the probe cannot
// refresh it.
func ReviewSnapshotProbeCredential(
	harness domain.HarnessClientKind, mode CodexAuthMode, inputRoot, snapshot string, now time.Time,
) (LineupProbeCredential, error) {
	if mode == CodexAuthCLIHeld {
		return LineupProbeCredential{}, errors.New(
			"a CLI-held sign-in has no auth snapshot; take its home with CLIHeldHomeProbeCredential")
	}
	provider, err := lineupProbeProvider(harness)
	if err != nil {
		return LineupProbeCredential{}, err
	}
	if !provider.acceptsAuthMode(mode) {
		return LineupProbeCredential{}, fmt.Errorf("%s reviewer does not take auth mode %q", harness, mode)
	}
	_, body, err := readCodexReviewInput(inputRoot, snapshot, maxCodexAuthSnapshotBytes)
	if err != nil {
		return LineupProbeCredential{}, fmt.Errorf("read review auth snapshot: %w", err)
	}
	derived, expires, err := provider.inspectAgentAuthSnapshot(mode, body)
	if err != nil {
		return LineupProbeCredential{}, fmt.Errorf("review auth snapshot: %w", err)
	}
	if provider.requiresExpiringCredential() && (expires == nil || expires.Before(now.Add(lineupProbeCodexExpiryFloor))) {
		return LineupProbeCredential{}, errors.New(
			"review auth snapshot's access token expires within ten minutes; run freesided renew-codex first")
	}
	return LineupProbeCredential{mode: mode, body: derived}, nil
}

// LineupProbe is one call to make through an image.
type LineupProbe struct {
	// Harness is the CLI the image runs: claude_code or codex_cli.
	Harness domain.HarnessClientKind
	// Image is the digest-pinned image the role launches.
	Image string
	// Model is the launch model; empty sends none (Claude only).
	Model string
	// NativeEffort is the effort as the CLI takes it
	// (domain.TranslateEffort); empty sends none.
	NativeEffort string
	// Initialize asks the CLI what it can run instead of running a turn: the
	// control protocol's initialize request for Claude, the app-server's
	// model/list for Codex. It takes no Model or NativeEffort.
	Initialize bool
	Credential LineupProbeCredential
}

// LineupProbeOutput is what a probe printed, unjudged. Version is the CLI's
// --version output; Stdout and Stderr are the call's; ExitStatus is its exit
// status. ProviderReached reports whether the egress proxy relayed at least
// one byte from the provider, which tells a call the provider refused from
// one that never reached it; JudgeLineupProbe does not read it.
type LineupProbeOutput struct {
	Version         []byte
	Stdout          []byte
	Stderr          []byte
	ExitStatus      int
	ProviderReached bool
}

func (p LineupProbe) validate() error {
	provider, err := lineupProbeProvider(p.Harness)
	if err != nil {
		return err
	}
	switch {
	case !digestPinnedImagePattern.MatchString(p.Image):
		return errors.New("lineup probe image is not digest-pinned")
	case p.Harness == domain.HarnessClientCodexCLI && !p.Initialize && p.Model == "":
		return errors.New("a Codex lineup probe needs a model")
	case p.Initialize && (p.Model != "" || p.NativeEffort != ""):
		return errors.New("an initialize probe sends no model or effort")
	case !lineupProbeValue(p.Model) || !lineupProbeValue(p.NativeEffort):
		return errors.New("lineup probe model or effort is not a single option value")
	case p.Credential.home != nil:
		return errors.New("a CLI-held home is probed mounted read-only, never copied into a probe")
	case len(p.Credential.body) == 0 || !provider.acceptsAuthMode(p.Credential.mode):
		return fmt.Errorf("lineup probe credential does not fit the %s harness", p.Harness)
	}
	return nil
}

// lineupProbeValue admits what a launch passes as one option value: no
// leading dash, no space or control character. Empty means "send none".
func lineupProbeValue(v string) bool {
	return len(v) <= 256 && !strings.HasPrefix(v, "-") &&
		!strings.ContainsFunc(v, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

func lineupProbeProvider(harness domain.HarnessClientKind) (reviewProvider, error) {
	switch harness {
	case domain.HarnessClientClaudeCode:
		return claudeReviewProvider{}, nil
	case domain.HarnessClientCodexCLI:
		return codexReviewProvider{}, nil
	case domain.HarnessClientAntigravityCLI:
		// No Antigravity probe exists yet; the fallback refuses it.
	}
	return nil, fmt.Errorf("no lineup probe for harness %q", harness)
}

// outputCap bounds each output file the probe's export carries.
func (p LineupProbe) outputCap() int64 {
	if p.Initialize {
		return lineupProbeInitializeOutputCap
	}
	return lineupProbeOutputCap
}

// lineupProbeCommand is the container's whole program. It waits for the
// host's ready copy, takes the credential out of the stage, prints the CLI
// build, runs one call with the launch's flags, and records the call's exit
// status. The prompt is a positional argument, never shell text; an
// initialize probe sends fixed requests instead, and no caller text reaches
// the shell either way.
func lineupProbeCommand(p LineupProbe, homeTarget, configTarget string) []string {
	stagedCredential := shellQuote(lineupProbeStageDir + "/" + lineupProbeCredName)
	prologue := "set -e; mkdir -p " + shellQuote(homeTarget) + " " + shellQuote(configTarget) + " " +
		shellQuote(lineupProbeOutDir) + "; cd " + shellQuote(homeTarget) + "; " +
		"n=0; while [ ! -f " + shellQuote(lineupProbeReadyDir+"/"+seedReadyFile) + " ]; do n=$((n+1)); [ \"$n\" -le " +
		strconv.Itoa(lineupProbeReadyTicks) + " ] || exit 1; sleep 1; done; "
	outputs := " < /dev/null > " + shellQuote(lineupProbeStdout) + " 2> " + shellQuote(lineupProbeStderr) + "; "
	var call string
	switch p.Harness {
	case domain.HarnessClientClaudeCode:
		// The flags are claudeinference's judgment launch (commandArgs) and
		// the review's --safe-mode; a writer's launch takes the same model
		// and effort options. An initialize probe reads its request from a
		// pipe as stream-json and answers it at end of input; sh's $? after
		// the pipe is the CLI's status.
		invocation := "CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p \"$1\" --output-format json" +
			lineupProbeOption("--model", p.Model) + lineupProbeOption("--effort", p.NativeEffort)
		stdio := outputs
		if p.Initialize {
			invocation = "printf '%s\\n' " + shellQuote(lineupProbeInitializeRequest) + " | " +
				"CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p --input-format stream-json --output-format stream-json --verbose"
			stdio = strings.TrimPrefix(outputs, " < /dev/null")
		}
		call = "token=\"$(cat " + stagedCredential + ")\"; rm -rf " + shellQuote(lineupProbeStageDir) + "; set +e; " +
			"claude --version > " + shellQuote(lineupProbeVersion) + " 2>&1; " + invocation +
			" --safe-mode --tools '' --strict-mcp-config --mcp-config " + shellQuote(`{"mcpServers":{}}`) +
			" --no-session-persistence --max-turns 1" + stdio +
			"status=$?; unset token; "
	case domain.HarnessClientCodexCLI:
		// The flags are codexReviewCommand's, without the review's schema,
		// output file, and workspace access check.
		auth := shellQuote(CodexAuthFileTarget)
		effort := ""
		if p.NativeEffort != "" {
			effort = " -c " + shellQuote("model_reasoning_effort=\""+p.NativeEffort+"\"")
		}
		invocation := "codex exec --json --ephemeral --skip-git-repo-check -s read-only -C " + shellQuote(homeTarget) +
			" -m " + shellQuote(p.Model) + effort +
			" -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules" +
			" --disable apps -c " + shellQuote("web_search=\"disabled\"") + " -- \"$1\"" + outputs +
			"status=$?; "
		if p.Initialize {
			invocation = codexModelListSession()
		}
		call = "cp " + stagedCredential + " " + auth + "; chmod 0600 " + auth + "; rm -rf " +
			shellQuote(lineupProbeStageDir) + "; set +e; " +
			"codex --version > " + shellQuote(lineupProbeVersion) + " 2>&1; " +
			invocation + "rm -rf " + shellQuote(configTarget) + "; "
	case domain.HarnessClientAntigravityCLI:
		// Unreachable: lineupProbeProvider refuses this harness before a
		// probe builds its command.
	}
	return []string{
		"sh", "-c", prologue + call +
			"printf '%s\\n' \"$status\" > " + shellQuote(lineupProbeStatus) + "; sync; exit 0",
		"freeside-lineup-probe", LineupProbePrompt,
	}
}

// codexModelListSession is a Codex initialize probe's call: one app-server
// session over stdio that answers initialize, then model/list page by page.
// The app-server answers out of order, among notifications, and exits at end
// of input without answering what is still in flight, so the script holds
// its input pipe open on fd 3 and writes each request only once the last
// one's answer is in stdout. A cursor reaches jq only through --arg, and a
// server-sent request, which carries a method beside its id, is never read
// as an answer. SIGPIPE is ignored so an app-server that exits early fails
// the next write, not the script, and its status is still recorded; a wait
// for an answer also ends when the app-server has exited. The script stops
// at the first page with no cursor, at the page cap, or when the answer
// budget runs out, then closes the input and kills an app-server that has
// not exited within the exit wait; the decoder judges what arrived.
func codexModelListSession() string {
	stdout := shellQuote(lineupProbeStdout)
	input := shellQuote(lineupProbeInput)
	answer := `first(inputs | select(type == "object" and (has("method") | not) and .id == $id))`
	request := `{id: $id, method: "model/list", params: ({limit: ` + strconv.Itoa(lineupProbeCodexPageLimit) +
		`} + (if $cursor == "" then {} else {cursor: $cursor} end))}`
	return "trap '' PIPE; rm -f " + input + "; mkfifo " + input + "; " +
		"codex app-server --listen stdio:// < " + input + " > " + stdout + " 2> " + shellQuote(lineupProbeStderr) +
		" & pid=$!; exec 3> " + input + "; t=0; " +
		"answered() { jq -en --argjson id \"$1\" " + shellQuote(answer) + " < " + stdout + " > /dev/null 2>&1; }; " +
		"await() { until answered \"$1\"; do kill -0 \"$pid\" 2> /dev/null || { answered \"$1\"; return; }; " +
		"t=$((t+1)); [ \"$t\" -le " + strconv.Itoa(lineupProbeCodexAnswerTicks) + " ] || return 1; sleep 1; done; }; " +
		"printf '%s\\n' " + shellQuote(lineupProbeCodexInitializeRequest) + " >&3; " +
		"if await 1; then printf '%s\\n' " + shellQuote(lineupProbeCodexInitialized) + " >&3; id=2; cursor=; " +
		"while [ \"$id\" -le " + strconv.Itoa(lineupProbeCodexMaxPages+1) + " ]; do " +
		"jq -nc --argjson id \"$id\" --arg cursor \"$cursor\" " + shellQuote(request) + " >&3; " +
		"await \"$id\" || break; " +
		"cursor=\"$(jq -rn --argjson id \"$id\" " + shellQuote(answer+" | .result.nextCursor // empty") +
		" < " + stdout + ")\"; [ -n \"$cursor\" ] || break; id=$((id+1)); done; fi; " +
		"exec 3>&-; t=0; while kill -0 \"$pid\" 2> /dev/null && [ \"$t\" -lt " + strconv.Itoa(lineupProbeCodexExitTicks) +
		" ]; do t=$((t+1)); sleep 1; done; kill \"$pid\" 2> /dev/null; wait \"$pid\"; status=$?; rm -f " + input + "; "
}

func lineupProbeOption(flag, value string) string {
	if value == "" {
		return ""
	}
	return " " + flag + " " + shellQuote(value)
}

// ProbeLineupImage runs one probe container: a network it attests as its own
// and host-only before its CONNECT proxy starts, a proxy that admits only the
// credential's provider endpoint, and a container verified against its spec
// before it starts, given its credential once it runs, and exported once it
// stops on its own within its memory limit; a memory-limit kill returns the
// helper role runner's *MemoryLimitError. Every object it creates carries a
// fresh ownership label and is removed before it returns. authorize, when
// set, grants the container and network names before either is created, as
// preflight's helpers do.
func ProbeLineupImage(
	ctx context.Context, rt Runtime, p LineupProbe, authorize RuntimeResourceAuthorizer,
) (LineupProbeOutput, error) {
	return probeLineupImage(ctx, rt, p, authorize, Config{})
}

// lineupProbeContainerName and lineupProbeNetworkName are one lineup probe's
// runtime objects, named by a slice of its fresh ownership label.
func lineupProbeContainerName(ownerSlice string) string {
	return wardname.BareName(wardname.LineupProbePrefix, ownerSlice)
}

func lineupProbeNetworkName(ownerSlice string) string {
	return wardname.Name(wardname.LineupProbePrefix, ownerSlice, wardname.Egress)
}

// probeLineupImage is ProbeLineupImage with the ward settings it runs under,
// so a test can inject the proxy's upstream dialer.
func probeLineupImage(
	ctx context.Context, rt Runtime, p LineupProbe, authorize RuntimeResourceAuthorizer, base Config,
) (LineupProbeOutput, error) {
	if rt == nil {
		return LineupProbeOutput{}, errors.New("lineup probe requires a runtime")
	}
	if err := p.validate(); err != nil {
		return LineupProbeOutput{}, err
	}
	cfg := base.withDefaults()
	owner, err := newOwnershipLabel()
	if err != nil {
		return LineupProbeOutput{}, err
	}
	name := lineupProbeContainerName(owner.Value[:12])
	network := lineupProbeNetworkName(owner.Value[:12])
	if authorize != nil {
		if err := authorize(ctx, RuntimeResourceNames{Containers: []string{name}, Networks: []string{network}}); err != nil {
			return LineupProbeOutput{}, err
		}
	}
	run := &lineupProbeRun{
		cfg: cfg, ops: newRuntimeOps(rt, cfg), rt: rt, owner: owner, name: name, network: network,
		labels: append(runLabels("lineup-probe-"+owner.Value[:12]), owner),
	}
	out, runErr := run.probe(ctx, p)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), max(cfg.TeardownTimeout, time.Second))
	defer cancel()
	if cleanupErr := run.teardown(cleanupCtx); cleanupErr != nil {
		return LineupProbeOutput{}, errors.Join(runErr, cleanupErr)
	}
	if runErr != nil {
		return LineupProbeOutput{}, runErr
	}
	return out, nil
}

type lineupProbeRun struct {
	cfg                   Config
	ops                   runtimeOps
	rt                    Runtime
	owner                 Label
	labels                []Label
	name, network         string
	container, networkObj objectClaim
	proxy                 *connectProxy
}

func (r *lineupProbeRun) probe(ctx context.Context, p LineupProbe) (LineupProbeOutput, error) {
	provider, err := lineupProbeProvider(p.Harness)
	if err != nil {
		return LineupProbeOutput{}, err
	}
	if err := r.openEgress(ctx, p.Credential.mode.providerEndpoints()); err != nil {
		return LineupProbeOutput{}, err
	}
	spec := ContainerSpec{
		Name: r.name, Image: p.Image,
		Command: lineupProbeCommand(p, provider.homeTarget(), provider.configHomeTarget()),
		Env:     append(provider.containerEnv(), proxyEnvironment(r.proxy.URL())...),
		Labels:  slices.Clone(r.labels), Network: r.network,
		Size: DefaultLaunchSize(LaunchReview),
	}
	// readProof is the runner's one step between the stop and the delete,
	// so it carries the export; the output leaves through out, and the
	// runner gets no proof bytes to judge.
	var out LineupProbeOutput
	if err := r.ops.runHelperRole(ctx, helperRole{
		spec: spec, label: "lineup probe container", claim: &r.container, owner: r.owner,
		check: CheckTeardown, class: LaunchReview, timeout: lineupProbeTimeout,
		verify:     func(rep InspectReport) error { return verifyAgentAllowlist(rep, spec) },
		afterStart: func(ctx context.Context) error { return r.deliver(ctx, p.Credential) },
		readProof: func(ctx context.Context) ([]byte, error) {
			var err error
			out, err = r.collect(ctx, p.outputCap())
			return nil, err
		},
	}); err != nil {
		return LineupProbeOutput{}, err
	}
	// The container has stopped, and the proxy stays open until teardown.
	out.ProviderReached = !r.proxy.LastProviderByte().IsZero()
	return out, nil
}

func (r *lineupProbeRun) openEgress(ctx context.Context, endpoints []string) error {
	r.networkObj.attempted = true
	if err := r.rt.CreateNetwork(ctx, r.network, slices.Clone(r.labels)); err != nil {
		return fmt.Errorf("create lineup probe network: %w", err)
	}
	r.networkObj.owned = true
	report, err := r.rt.InspectNetwork(ctx, r.network)
	if err != nil {
		return fmt.Errorf("inspect lineup probe network: %w", err)
	}
	if r.networkObj.fingerprint, err = attestHostOnlyNetwork(report, r.network, r.owner, "lineup probe"); err != nil {
		return err
	}
	r.proxy, err = startConnectProxy(
		context.WithoutCancel(ctx), report.IPv4Gateway, report.IPv4Subnet,
		endpoints, r.cfg.EgressProxyTimeout, r.cfg.EgressDialContext, time.Now,
	)
	if err != nil {
		return fmt.Errorf("start lineup probe proxy: %w", err)
	}
	return nil
}

// deliver copies the credential, then the ready sentinel, into the running
// container. The host's staged copy lives in a private temporary directory
// removed before this returns.
func (r *lineupProbeRun) deliver(ctx context.Context, credential LineupProbeCredential) (retErr error) {
	stage, err := os.MkdirTemp("", "freeside-lineup-probe-")
	if err != nil {
		return errors.New("create lineup probe staging directory")
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			retErr = errors.Join(retErr, errors.New("remove lineup probe staging directory"))
		}
	}()
	input, ready := filepath.Join(stage, "input"), filepath.Join(stage, "ready")
	for _, dir := range []string{input, ready} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return errors.New("create lineup probe staging directory")
		}
	}
	if err := os.WriteFile(filepath.Join(input, lineupProbeCredName), credential.body, 0o600); err != nil {
		return errors.New("stage lineup probe credential")
	}
	if err := os.WriteFile(filepath.Join(ready, seedReadyFile), []byte("ready\n"), 0o600); err != nil {
		return errors.New("stage lineup probe ready sentinel")
	}
	for _, copy := range []struct{ source, target string }{
		{input, lineupProbeStageDir}, {ready, lineupProbeReadyDir},
	} {
		copyCtx, cancel := context.WithTimeout(ctx, time.Minute)
		err := r.rt.CopyIntoContainer(copyCtx, r.name, copy.source, copy.target)
		cancel()
		if err != nil {
			// The runtime's error names paths, never file contents.
			return fmt.Errorf("copy lineup probe input: %w", err)
		}
	}
	return nil
}

// collect exports the stopped container and reads its four output files,
// each within outputCap.
func (r *lineupProbeRun) collect(ctx context.Context, outputCap int64) (out LineupProbeOutput, retErr error) {
	dir, err := os.MkdirTemp("", "freeside-lineup-probe-export-")
	if err != nil {
		return LineupProbeOutput{}, errors.New("create lineup probe export directory")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			out, retErr = LineupProbeOutput{}, errors.Join(retErr, errors.New("remove lineup probe export directory"))
		}
	}()
	if err := ctx.Err(); err != nil {
		return LineupProbeOutput{}, err
	}
	exportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lineupProbeExportTimeout)
	defer cancel()
	tarPath := filepath.Join(dir, "rootfs.tar")
	if err := r.ops.materializeRootFS(exportCtx, r.name, tarPath, CheckTeardown); err != nil {
		// The CLI runtime's error holds the killed process's exit status,
		// and names the deadline only in its text, so the budget's own
		// context says whether the export ran out of time.
		if exportCtx.Err() != nil {
			return LineupProbeOutput{}, fmt.Errorf("%s: %w", lineupProbeExportStalled, err)
		}
		return LineupProbeOutput{}, err
	}
	if err := ctx.Err(); err != nil {
		return LineupProbeOutput{}, err
	}
	f, err := os.Open(tarPath) //nolint:gosec // G304: gate-owned path under a fresh temp directory.
	if err != nil {
		return LineupProbeOutput{}, errors.New("open lineup probe export")
	}
	defer func() { _ = f.Close() }() // Read-only descriptor.
	return readLineupProbeArchive(f, outputCap)
}

// readLineupProbeArchive walks the export once. It returns the four output
// files and refuses an archive that still holds the staged credential or
// CODEX_HOME, a duplicate output entry, or an output that is not a
// regular file within outputCap. A missing version, stdout, or stderr reads
// as empty; a missing or malformed status fails, since without it the probe
// never ran to its end.
func readLineupProbeArchive(r io.Reader, outputCap int64) (LineupProbeOutput, error) {
	want := map[string]*[]byte{}
	var out LineupProbeOutput
	var status []byte
	for p, dst := range map[string]*[]byte{
		lineupProbeVersion: &out.Version, lineupProbeStdout: &out.Stdout,
		lineupProbeStderr: &out.Stderr, lineupProbeStatus: &status,
	} {
		want[strings.TrimPrefix(p, "/")] = dst
	}
	forbidden := []string{
		strings.TrimPrefix(lineupProbeStageDir, "/"), strings.TrimPrefix(CodexHomeTarget, "/"),
	}
	seen := map[string]bool{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return LineupProbeOutput{}, fmt.Errorf("read lineup probe export: %w", err)
		}
		if len(hdr.Name) > maxArchivePathBytes {
			return LineupProbeOutput{}, errors.New("lineup probe export entry path exceeds the length cap")
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		for _, f := range forbidden {
			if name == f || strings.HasPrefix(name, f+"/") {
				return LineupProbeOutput{}, errors.New("lineup probe export still holds the credential")
			}
		}
		dst, ok := want[name]
		if !ok {
			continue
		}
		if seen[name] {
			return LineupProbeOutput{}, fmt.Errorf("lineup probe export carries %s twice", name)
		}
		seen[name] = true
		if hdr.Typeflag != tar.TypeReg || hdr.Size > outputCap {
			return LineupProbeOutput{}, fmt.Errorf("lineup probe output %s is not a regular file within the cap", name)
		}
		body, err := io.ReadAll(io.LimitReader(tr, outputCap+1))
		if err != nil || int64(len(body)) > outputCap {
			return LineupProbeOutput{}, fmt.Errorf("read lineup probe output %s", name)
		}
		*dst = body
	}
	code, err := strconv.Atoi(strings.TrimSuffix(string(status), "\n"))
	if err != nil || code < 0 || code > 255 {
		return LineupProbeOutput{}, errors.New("lineup probe recorded no exit status")
	}
	out.ExitStatus = code
	return out, nil
}

// teardown reaps whatever the run still owns, closing the proxy first so no
// connection outlives the network. A container the run still claims is
// reaped and then proved absent from a fresh listing, whatever the reap
// returned, because a runtime can report a delete it didn't do. Until that
// proof, the reap is retried within the teardown budget, for a runtime that
// answered one inspect or listing with a timeout (#3718). While the container
// may still be there, the network is left alone, since the runtime refuses to
// delete a network a container still uses, and the error names both objects
// and the commands that remove them.
func (r *lineupProbeRun) teardown(ctx context.Context) error {
	var errs []error
	if r.container.attempted {
		reapErr, absentErr := r.reapContainer(ctx)
		if reapErr != nil {
			errs = append(errs, fmt.Errorf("remove lineup probe container %s: %w", r.name, reapErr))
		}
		if absentErr != nil {
			if r.proxy != nil {
				errs = append(errs, r.proxy.Close())
			}
			return errors.Join(append([]error{lineupProbeLeftBehind(r.name, r.network)}, append(errs, absentErr)...)...)
		}
	}
	if r.proxy != nil {
		errs = append(errs, r.proxy.Close())
	}
	if r.networkObj.attempted {
		errs = append(errs, r.ops.teardownNetwork(ctx, r.network, r.networkObj, r.owner))
	}
	return errors.Join(errs...)
}

// reapContainer reaps the probe container and proves it absent, up to
// lineupProbeReapAttempts times, waiting lineupProbeReapRetryDelay between
// attempts, and returns the last attempt's reap and absence errors, or none
// once the container is proven absent. Each attempt re-inspects, so a retry
// deletes only what fresh evidence proves is this run's container.
func (r *lineupProbeRun) reapContainer(ctx context.Context) (reapErr, absentErr error) {
	for attempt := 1; ; attempt++ {
		reapErr = r.ops.reapUnlistedContainer(ctx, r.name, r.container, r.owner)
		absentErr = r.ops.verifyContainerAbsent(ctx, r.name, r.container, r.owner, CheckTeardown)
		if absentErr == nil {
			// A reap error beside a proven absence is noise: the retry's
			// inspect fails on the container an earlier attempt deleted.
			return nil, nil
		}
		if attempt == lineupProbeReapAttempts {
			return reapErr, absentErr
		}
		if err := r.cfg.Sleep(ctx, lineupProbeReapRetryDelay); err != nil {
			return reapErr, absentErr
		}
	}
}

// lineupProbeLeftBehind is the teardown error of a probe that could not
// prove its container gone, because the runtime kept it or couldn't list it.
// Its text is fixed apart from the probe's own two names, so it carries no
// runtime output. The container's filesystem held the staged credential and
// was never checked, so the operator deletes it rather than inspects it.
func lineupProbeLeftBehind(container, network string) error {
	return failf(CheckTeardown,
		"lineup probe left container %s and network %s behind: teardown could not prove the container gone, "+
			"and its filesystem, which held the staged credential, was not checked for it; "+
			"remove both with `container delete --force %s`, then `container network delete %s`",
		container, network, container, network)
}

// RecoverLineupProbeNetworks deletes the lineup probe networks a stale rig
// recorded and a killed probe left behind (#3447). No journal owns a probe's
// network: the rig manifest's write-ahead name is the only record, so this
// re-checks, from one fresh listing, that each present network is the one
// that name's probe made. A recorded name must parse as a probe network, and
// the network must show its labels, exactly one run label naming that name's
// owner slice, and exactly one ownership label, 32 hex digits, starting with
// that slice. Teardown then goes through teardownNetwork under that observed
// label, which re-lists and proves the network gone. Every present probe
// network is checked before any is deleted, so one that fails the check
// refuses the call and nothing is deleted. Names that don't parse are left to
// their own recovery.
//
// The caller holds the stale rig and database locks, has proved no runtime
// CLI process is active, and has already deleted the recorded containers, so
// no probe container still holds a network.
func RecoverLineupProbeNetworks(ctx context.Context, rt Runtime, recorded []string) error {
	if rt == nil {
		return fmt.Errorf("%w: runtime is required", ErrInvalidConfig)
	}
	probeSlices := map[string]string{}
	for _, name := range recorded {
		if slice, ok := wardname.LineupProbeNetworkSlice(name); ok {
			probeSlices[name] = slice
		}
	}
	if len(probeSlices) == 0 {
		return nil
	}
	networks, err := rt.ListNetworks(ctx)
	if err != nil {
		return fmt.Errorf("list networks for lineup probe recovery: %w", err)
	}
	owners := map[string]Label{}
	var refusals []error
	for name, slice := range probeSlices {
		candidate, found, err := uniqueNetwork(networks, name)
		if err != nil {
			refusals = append(refusals, err)
			continue
		}
		if !found {
			continue
		}
		owner, err := lineupProbeNetworkOwner(candidate, slice)
		if err != nil {
			refusals = append(refusals, err)
			continue
		}
		owners[name] = owner
	}
	if len(refusals) > 0 {
		return errors.Join(refusals...)
	}
	ops := newRuntimeOps(rt, Config{}.withDefaults())
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(owners)) {
		errs = append(errs, ops.teardownNetwork(ctx, name, objectClaim{attempted: true, owned: true}, owners[name]))
	}
	return errors.Join(errs...)
}

// lineupProbeNetworkOwner returns the ownership label that binds a listed
// network to the probe whose owner slice named it, or an error naming the
// network when its labels don't.
func lineupProbeNetworkOwner(network NetworkSummary, slice string) (Label, error) {
	if !network.LabelsObserved {
		return Label{}, fmt.Errorf("lineup probe network %q shows no labels; not deleting", network.Name)
	}
	var runs, owners []Label
	for _, label := range network.Labels {
		switch label.Key {
		case labelKey:
			runs = append(runs, label)
		case ownershipLabelKey:
			owners = append(owners, label)
		}
	}
	if len(runs) != 1 || runs[0].Value != "lineup-probe-"+slice {
		return Label{}, fmt.Errorf("lineup probe network %q carries no run label for its slice; not deleting", network.Name)
	}
	if len(owners) != 1 || !ownershipTokenFormat.MatchString(owners[0].Value) ||
		!strings.HasPrefix(owners[0].Value, slice) {
		return Label{}, fmt.Errorf("lineup probe network %q carries no ownership label for its slice; not deleting", network.Name)
	}
	return owners[0], nil
}

// ownershipTokenFormat is newOwnershipLabel's value: 16 random bytes in
// lowercase hex.
var ownershipTokenFormat = regexp.MustCompile(`^[0-9a-f]{32}$`)

// LineupProbeUsage is what the call reported spending. A nil field is one
// the CLI did not report.
type LineupProbeUsage struct {
	InputTokens  *int64  `json:"input_tokens"`
	OutputTokens *int64  `json:"output_tokens"`
	CostUSD      *string `json:"cost_usd"`
}

// LineupProbeVerdict is the judgment of one probe's output.
type LineupProbeVerdict struct {
	Passed bool
	// Refusal is the CLI's own account of a failed call, or a fixed
	// description when it gave none. Empty on a pass.
	Refusal string
	// CLIBuild is the first line of --version, as the CLI printed it.
	CLIBuild string
	Usage    LineupProbeUsage
}

// lineupProbeRefusalCap bounds the refusal text a verdict carries.
const lineupProbeRefusalCap = 1024

// JudgeLineupProbe judges one probe's output, from an image or from the
// judgment binary alike. A Claude call passes when it exits 0 with a result
// envelope that is not an error and names the requested model among the
// models that answered; a Codex call passes when it exits 0 and its last
// turn completed. Anything else is a refusal, whose text is the CLI's
// structured error message when it printed one and the tail of its stderr
// otherwise.
func JudgeLineupProbe(harness domain.HarnessClientKind, model string, out LineupProbeOutput) LineupProbeVerdict {
	verdict := LineupProbeVerdict{CLIBuild: firstLine(out.Version)}
	var passed bool
	var refusal string
	switch harness {
	case domain.HarnessClientClaudeCode:
		passed, refusal, verdict.Usage = judgeClaudeProbe(model, out)
	case domain.HarnessClientCodexCLI:
		passed, refusal, verdict.Usage = judgeCodexProbe(out)
	default:
		refusal = fmt.Sprintf("no lineup probe judgment for harness %q", harness)
	}
	if passed {
		verdict.Passed = true
		return verdict
	}
	if refusal == "" {
		refusal = lastLines(out.Stderr)
	}
	if refusal == "" {
		refusal = lastLines(out.Stdout)
	}
	if refusal == "" {
		refusal = fmt.Sprintf("the CLI exited %d with no error message", out.ExitStatus)
	}
	verdict.Refusal = truncateText(refusal, lineupProbeRefusalCap)
	return verdict
}

type claudeProbeEnvelope struct {
	Type         string       `json:"type"`
	IsError      *bool        `json:"is_error"`
	Result       string       `json:"result"`
	TotalCostUSD *json.Number `json:"total_cost_usd"`
	Usage        *struct {
		InputTokens  *int64 `json:"input_tokens"`
		OutputTokens *int64 `json:"output_tokens"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

func judgeClaudeProbe(model string, out LineupProbeOutput) (bool, string, LineupProbeUsage) {
	var envelope claudeProbeEnvelope
	found := false
	for line := range bytes.SplitSeq(out.Stdout, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || RejectDuplicateJSONKeys(line) != nil {
			continue
		}
		var candidate claudeProbeEnvelope
		if json.Unmarshal(line, &candidate) != nil || candidate.Type != "result" {
			continue
		}
		envelope, found = candidate, true
	}
	if !found {
		return false, "", LineupProbeUsage{}
	}
	var usage LineupProbeUsage
	if envelope.Usage != nil {
		usage.InputTokens, usage.OutputTokens = envelope.Usage.InputTokens, envelope.Usage.OutputTokens
	}
	if envelope.TotalCostUSD != nil {
		cost := envelope.TotalCostUSD.String()
		usage.CostUSD = &cost
	}
	if envelope.IsError == nil || *envelope.IsError {
		return false, envelope.Result, usage
	}
	if out.ExitStatus != 0 {
		return false, fmt.Sprintf("the CLI exited %d after a result that is not an error", out.ExitStatus), usage
	}
	if model == "" {
		return true, "", usage
	}
	answered := make([]string, 0, len(envelope.ModelUsage))
	for key := range envelope.ModelUsage {
		// The CLI may tag a model with its context variant, as in
		// "claude-opus-5-5[1m]".
		if key == model || strings.HasPrefix(key, model+"[") {
			return true, "", usage
		}
		answered = append(answered, key)
	}
	return false, fmt.Sprintf("the CLI answered with %q, not %q", answered, model), usage
}

func judgeCodexProbe(out LineupProbeOutput) (bool, string, LineupProbeUsage) {
	var usage LineupProbeUsage
	completed := false
	var errorMessage string
	for line := range bytes.SplitSeq(out.Stdout, []byte("\n")) {
		line = bytes.TrimSpace(line)
		eventType, _, ok := codexTurnEvent(line)
		if !ok {
			continue
		}
		switch eventType {
		case "turn.started", "turn.failed":
			completed = false
		case "turn.completed":
			completed = true
			var event struct {
				Usage *struct {
					InputTokens  *int64 `json:"input_tokens"`
					OutputTokens *int64 `json:"output_tokens"`
				} `json:"usage"`
			}
			if json.Unmarshal(line, &event) == nil && event.Usage != nil {
				usage.InputTokens, usage.OutputTokens = event.Usage.InputTokens, event.Usage.OutputTokens
			}
		case "error":
			// A stream error event carries its text at the top level; the
			// turn.failed that follows it repeats it under error.message.
			var event struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(line, &event) == nil && event.Message != "" {
				errorMessage = event.Message
			}
		}
	}
	if completed && out.ExitStatus == 0 {
		return true, "", usage
	}
	if message, failed := codexTerminalFailure(out.Stdout); failed && message != "" {
		return false, message, usage
	}
	return false, errorMessage, usage
}

func firstLine(b []byte) string {
	line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
	return truncateText(strings.TrimSpace(string(line)), 256)
}

// lastLines is the tail of a stream, up to the refusal cap, starting on a
// rune boundary.
func lastLines(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) > lineupProbeRefusalCap {
		b = b[len(b)-lineupProbeRefusalCap:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return strings.ToValidUTF8(string(b), "\uFFFD")
}

// truncateText cuts s to at most limit bytes on a rune boundary.
func truncateText(s string, limit int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
