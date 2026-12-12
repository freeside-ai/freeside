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
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

const (
	lineupProbeRoot                = "/var/lib/freeside/lineup-probe"
	lineupProbeStageDir            = "/lineup-probe-stage"
	lineupProbeReadyDir            = "/lineup-probe-ready"
	lineupProbeOutDir              = lineupProbeRoot + "/out"
	lineupProbeCredName            = "credential"
	lineupProbeVersion             = lineupProbeOutDir + "/version"
	lineupProbeStdout              = lineupProbeOutDir + "/stdout"
	lineupProbeStderr              = lineupProbeOutDir + "/stderr"
	lineupProbeStatus              = lineupProbeOutDir + "/status"
	lineupProbeResult              = lineupProbeOutDir + "/result"
	lineupProbeSchema              = lineupProbeOutDir + "/schema.json"
	lineupProbeOutputCap           = 64 << 10
	lineupProbeInitializeOutputCap = 1 << 20
	lineupProbeReadyTicks          = 60
	lineupProbeTimeout             = 4 * time.Minute
	lineupProbeExportTimeout       = 8 * time.Minute
	lineupProbeExportStalled       = "the lineup probe's export ran out of its 8-minute budget: Apple container's API server " +
		"builds the whole archive before it writes, and a heavily loaded host slows that down; " +
		"run the command again once the host is less busy, and if it fails again, " +
		"run `container system stop`, then `container system start`, which stops every container on this host"
	lineupProbeReapAttempts      = 3
	lineupProbeReapRetryDelay    = 5 * time.Second
	lineupProbeCodexExpiryFloor  = 10 * time.Minute
	LineupProbePrompt            = "Reply with the single word OK."
	lineupProbeInitializeRequest = `{"type":"control_request","request_id":"` + lineupProbeInitializeRequestID +
		`","request":{"subtype":"initialize"}}`
	lineupProbeInitializeRequestID    = "freeside-model-discovery"
	lineupProbeInput                  = lineupProbeRoot + "/input"
	lineupProbeCodexInitializeRequest = `{"id":1,"method":"initialize","params":{"clientInfo":` +
		`{"name":"` + lineupProbeInitializeRequestID + `","version":"1"}}}`
	lineupProbeCodexInitialized = `{"method":"initialized"}`
	lineupProbeCodexPageLimit   = 100
	lineupProbeCodexMaxPages    = 8
	lineupProbeCodexAnswerTicks = 120
	lineupProbeCodexExitTicks   = 10
)

const (
	lineupProbeAnswerPrompt = "Reply with a JSON object whose one field, answer, holds the word OK."
	lineupProbeReviewPrompt = "There is nothing to review. Reply with an empty findings list."
	lineupProbeAnswerSchema = `{"type":"object","properties":{"answer":{"type":"string"}},` +
		`"required":["answer"],"additionalProperties":false}`
)

type LineupProbeCredential struct {
	mode CodexAuthMode
	body []byte
	home *ReviewHome
	hold *cliHeldHomeLease
}

func SetupTokenProbeCredential(token SetupToken) LineupProbeCredential {
	return LineupProbeCredential{mode: CodexAuthSetupToken, body: token.Reveal()}
}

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

type LineupProbeShape string

const (
	LineupProbeWord           LineupProbeShape = "word"
	LineupProbeWriterAnswer   LineupProbeShape = "writer_answer"
	LineupProbeReviewFindings LineupProbeShape = "review_findings"
)

var AllLineupProbeShapes = []LineupProbeShape{LineupProbeWord, LineupProbeWriterAnswer, LineupProbeReviewFindings}

func (s LineupProbeShape) valid() bool {
	switch s {
	case LineupProbeWord, LineupProbeWriterAnswer, LineupProbeReviewFindings:
		return true
	default:
		return false
	}
}

type LineupProbe struct {
	Harness       domain.HarnessClientKind
	Image         string
	Model         string
	NativeEffort  string
	Initialize    bool
	Shape         LineupProbeShape
	Credential    LineupProbeCredential
	ScratchParent string
}

type LineupProbeOutput struct {
	Version         []byte
	Stdout          []byte
	Stderr          []byte
	Result          []byte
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
	case !p.Shape.valid():
		return fmt.Errorf("lineup probe shape %q is not one this probe runs", p.Shape)
	case p.Initialize && p.Shape != LineupProbeWord:
		return errors.New("an initialize probe asks for no structured answer")
	case p.Shape == LineupProbeWriterAnswer && p.Harness != domain.HarnessClientClaudeCode:
		return fmt.Errorf("no writer lineup probe for harness %q", p.Harness)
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
	case p.ScratchParent != "" && !cleanAbs(p.ScratchParent):
		return fmt.Errorf("lineup probe scratch parent %q is not a clean absolute non-root path", p.ScratchParent)
	}
	return nil
}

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
	}
	return nil, fmt.Errorf("no lineup probe for harness %q", harness)
}

func (p LineupProbe) outputCap() int64 {
	if p.Initialize {
		return lineupProbeInitializeOutputCap
	}
	return lineupProbeOutputCap
}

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
		format := " --output-format json"
		switch p.Shape {
		case LineupProbeWriterAnswer:
			format = " --output-format stream-json --verbose --json-schema " + shellQuote(lineupProbeAnswerSchema)
		case LineupProbeReviewFindings:
			format = " --output-format stream-json --verbose --json-schema " + shellQuote(reviewFindingsJSONSchema)
		case LineupProbeWord:
		}
		invocation := "CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p \"$1\"" + format +
			lineupProbeOption("--model", p.Model) + lineupProbeOption("--effort", p.NativeEffort)
		stdio := outputs
		if p.Initialize {
			invocation = "printf '%s\\n' " + shellQuote(lineupProbeInitializeRequest) + " | " +
				"CLAUDE_CODE_OAUTH_TOKEN=\"$token\" claude -p --input-format stream-json --output-format stream-json --verbose"
			stdio = strings.TrimPrefix(outputs, " < /dev/null")
		}
		extract := ""
		if p.Shape == LineupProbeReviewFindings {
			extract = "jq -n -e " + shellQuote(claudeReviewSingleTerminalAnswer) + " " + shellQuote(lineupProbeStdout) +
				" > " + shellQuote(lineupProbeResult) + " 2>/dev/null; "
		}
		call = "token=\"$(cat " + stagedCredential + ")\"; rm -rf " + shellQuote(lineupProbeStageDir) + "; set +e; " +
			"claude --version > " + shellQuote(lineupProbeVersion) + " 2>&1; " + invocation +
			" --safe-mode --tools '' --strict-mcp-config --mcp-config " + shellQuote(`{"mcpServers":{}}`) +
			" --no-session-persistence --max-turns 1" + stdio +
			"status=$?; unset token; " + extract
	case domain.HarnessClientCodexCLI:
		auth := shellQuote(CodexAuthFileTarget)
		effort := ""
		if p.NativeEffort != "" {
			effort = " -c " + shellQuote("model_reasoning_effort=\""+p.NativeEffort+"\"")
		}
		schema, structured := "", ""
		if p.Shape == LineupProbeReviewFindings {
			schema = "printf '%s' " + shellQuote(reviewFindingsJSONSchema) + " > " + shellQuote(lineupProbeSchema) + "; "
			structured = " --output-schema " + shellQuote(lineupProbeSchema) +
				" --output-last-message " + shellQuote(lineupProbeResult)
		}
		invocation := schema + "codex exec --json --ephemeral --skip-git-repo-check -s read-only -C " + shellQuote(homeTarget) +
			" -m " + shellQuote(p.Model) + effort +
			" -c project_doc_max_bytes=0 --ignore-user-config --ignore-rules" +
			" --disable apps -c " + shellQuote("web_search=\"disabled\"") + structured + " -- \"$1\"" + outputs +
			"status=$?; "
		if p.Initialize {
			invocation = codexModelListSession()
		}
		call = "cp " + stagedCredential + " " + auth + "; chmod 0600 " + auth + "; rm -rf " +
			shellQuote(lineupProbeStageDir) + "; set +e; " +
			"codex --version > " + shellQuote(lineupProbeVersion) + " 2>&1; " +
			invocation + "rm -rf " + shellQuote(configTarget) + "; "
	case domain.HarnessClientAntigravityCLI:
	}
	return []string{
		"sh", "-c", prologue + call +
			"printf '%s\\n' \"$status\" > " + shellQuote(lineupProbeStatus) + "; sync; exit 0",
		"freeside-lineup-probe", p.Shape.prompt(),
	}
}

func (s LineupProbeShape) prompt() string {
	switch s {
	case LineupProbeWriterAnswer:
		return lineupProbeAnswerPrompt
	case LineupProbeReviewFindings:
		return lineupProbeReviewPrompt
	case LineupProbeWord:
	}
	return LineupProbePrompt
}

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

func ProbeLineupImage(
	ctx context.Context, rt Runtime, p LineupProbe, authorize RuntimeResourceAuthorizer,
) (LineupProbeOutput, error) {
	return probeLineupImage(ctx, rt, p, authorize, Config{ScratchParent: p.ScratchParent})
}

func lineupProbeContainerName(ownerSlice string) string {
	return wardname.BareName(wardname.LineupProbePrefix, ownerSlice)
}

func lineupProbeNetworkName(ownerSlice string) string {
	return wardname.Name(wardname.LineupProbePrefix, ownerSlice, wardname.Egress)
}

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
	if err := r.openEgress(ctx, codexAuthProviderEndpoints(p.Credential.mode)); err != nil {
		return LineupProbeOutput{}, err
	}
	spec := ContainerSpec{
		Name: r.name, Image: p.Image,
		Command: lineupProbeCommand(p, provider.homeTarget(), provider.configHomeTarget()),
		Env:     append(provider.containerEnv(), proxyEnvironment(r.proxy.URL())...),
		Labels:  slices.Clone(r.labels), Network: r.network,
		Size: DefaultLaunchSize(LaunchReview),
	}
	var out LineupProbeOutput
	if err := r.ops.runHelperRole(ctx, helperRole{
		spec: spec, label: "lineup probe container", claim: &r.container, owner: r.owner,
		check: CheckTeardown, class: LaunchReview, timeout: lineupProbeTimeout,
		verify:     func(rep InspectReport) error { return verifyAgentAllowlist(rep, spec, "") },
		afterStart: func(ctx context.Context) error { return r.deliver(ctx, p.Credential) },
		readProof: func(ctx context.Context) ([]byte, error) {
			var err error
			out, err = r.collect(ctx, p.outputCap())
			return nil, err
		},
	}); err != nil {
		return LineupProbeOutput{}, err
	}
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

func (r *lineupProbeRun) deliver(ctx context.Context, credential LineupProbeCredential) (retErr error) {
	stage, err := os.MkdirTemp(r.cfg.ScratchParent, "freeside-lineup-probe-")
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
			return fmt.Errorf("copy lineup probe input: %w", err)
		}
	}
	return nil
}

func (r *lineupProbeRun) collect(ctx context.Context, outputCap int64) (out LineupProbeOutput, retErr error) {
	dir, err := os.MkdirTemp(r.cfg.ScratchParent, "freeside-lineup-probe-export-")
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
	defer func() { _ = f.Close() }()
	return readLineupProbeArchive(f, outputCap)
}

func readLineupProbeArchive(r io.Reader, outputCap int64) (LineupProbeOutput, error) {
	want := map[string]*[]byte{}
	var out LineupProbeOutput
	var status []byte
	for p, dst := range map[string]*[]byte{
		lineupProbeVersion: &out.Version, lineupProbeStdout: &out.Stdout,
		lineupProbeStderr: &out.Stderr, lineupProbeStatus: &status, lineupProbeResult: &out.Result,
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

func (r *lineupProbeRun) reapContainer(ctx context.Context) (reapErr, absentErr error) {
	for attempt := 1; ; attempt++ {
		reapErr = r.ops.reapUnlistedContainer(ctx, r.name, r.container, r.owner)
		absentErr = r.ops.verifyContainerAbsent(ctx, r.name, r.container, r.owner, CheckTeardown)
		if absentErr == nil {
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

func lineupProbeLeftBehind(container, network string) error {
	return failf(CheckTeardown,
		"lineup probe left container %s and network %s behind: teardown could not prove the container gone, "+
			"and its filesystem, which held the staged credential, was not checked for it; "+
			"remove both with `container delete --force %s`, then `container network delete %s`",
		container, network, container, network)
}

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

var ownershipTokenFormat = regexp.MustCompile(`^[0-9a-f]{32}$`)

type LineupProbeUsage struct {
	InputTokens  *int64  `json:"input_tokens"`
	OutputTokens *int64  `json:"output_tokens"`
	CostUSD      *string `json:"cost_usd"`
}

type LineupProbeVerdict struct {
	Passed   bool
	Refusal  string
	CLIBuild string
	Usage    LineupProbeUsage
}

const lineupProbeRefusalCap = 1024

func TruncateLineupProbeRefusal(refusal string) string {
	return truncateText(refusal, lineupProbeRefusalCap)
}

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

func DecodeLineupProbeAnswer(payload []byte) error {
	var answer struct {
		Answer *string `json:"answer"`
	}
	if err := strictjson.Decode(payload, &answer, strictjson.RejectInvalidUTF8, lineupProbeOutputCap); err != nil {
		return fmt.Errorf("the answer is not the probe's answer object: %w", err)
	}
	if answer.Answer == nil {
		return errors.New("the answer object has no answer field")
	}
	return nil
}

func DecodeLineupProbeReview(harness domain.HarnessClientKind, out LineupProbeOutput) error {
	provider, err := lineupProbeProvider(harness)
	if err != nil {
		return err
	}
	document, failure := provider.ReviewFindingsDocument(out.Result, out.Stdout)
	if failure != nil {
		return errors.New(failure.Message)
	}
	if _, malformed := reviewjournal.DecodeReviewFindingsDocument(document); malformed != "" {
		return errors.New(malformed)
	}
	return nil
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
		eventType, _, ok := reviewjournal.CodexTurnEvent(line)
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
	if message, failed := reviewjournal.CodexTerminalFailure(out.Stdout); failed && message != "" {
		return false, message, usage
	}
	return false, errorMessage, usage
}

func firstLine(b []byte) string {
	line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
	return truncateText(strings.TrimSpace(string(line)), 256)
}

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
