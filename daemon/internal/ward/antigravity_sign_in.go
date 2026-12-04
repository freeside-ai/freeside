package ward

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/wardname"
)

// The Antigravity guests (#3945) are the only containers that touch an
// Antigravity home volume outside a run. The CLI holds its own Google
// sign-in in that home (plan §5.4, Antigravity: A Sign-In the CLI Holds), so
// the daemon never reads, copies, stages, or refreshes it: every guest runs a
// fixed, daemon-authored command on the digest-pinned agy image, and the
// daemon learns only an exit status, a fixed phrase's presence, or the plan
// tier's name. No guest uses ExportRootFS, CopyIntoContainer, or ExecRead.
//
//   - The sign-in guest mounts the home writable, alone, with the operator's
//     terminal attached, and runs `agy acp --login`. Its exit status decides
//     nothing; the next two guests do.
//   - The trust guest is networkless and reads the home's settings.json for
//     a trustedWorkspaces key, which an interactive session can write to
//     widen trust for every later run (spike item 2).
//   - The check guest runs `agy models` and reads whether the CLI is signed
//     in from its status and one fixed phrase.
//   - The tier guest opens an ACP session and reads the plan tier's name,
//     which is display text only.
//
// Every guest but the sign-in guest mounts the home read-only. Each runs
// under its own fresh ownership label, inside its own timeout, and is proved
// deleted, with its network, before the next one starts.
const (
	antigravityHomeTarget = "/root"
	antigravityBinary     = "/usr/local/bin/agy"
	// antigravitySettingsFile is the CLI's settings, beside its token
	// (spike item 2).
	antigravitySettingsFile = antigravityHomeTarget + "/.gemini/antigravity-cli/settings.json"
	// antigravitySignInTimeout bounds the operator's sign-in: opening the
	// link on another device, signing in, and pasting the code back. It sits
	// inside the enrollment lease with room for the other guests.
	antigravitySignInTimeout = 20 * time.Minute
	// antigravityGuestTimeout bounds every other guest from start to exit: a
	// VM start and one short CLI call.
	antigravityGuestTimeout = 2 * time.Minute
	// antigravityStoppedWait bounds the stopped wait after an attached start
	// returned, when the init process has already exited.
	antigravityStoppedWait = time.Minute
	// antigravityTierAnswerBudget bounds the tier guest's ACP answers, and
	// antigravityTierGuestLimit the guest's own life, so the guest ends a
	// session the CLI keeps open after its input closes.
	antigravityTierAnswerBudget = 30 * time.Second
	antigravityTierGuestLimit   = "45"
	// antigravityOutputCap bounds what the check guest's output is matched
	// against, as lineupProbeOutputCap bounds a probe's.
	antigravityOutputCap = 64 << 10
	// antigravityACPLineCap and antigravityACPOutputCap bound one ACP
	// message and the whole tier conversation.
	antigravityACPLineCap   = 64 << 10
	antigravityACPOutputCap = 1 << 20
	// antigravityTierNameCap bounds the tier's display name.
	antigravityTierNameCap = 128
	// antigravitySignedOutPhrase is what `agy models` prints signed out
	// (spike item 6).
	antigravitySignedOutPhrase = "Please sign in"
	// antigravityTrustFound and antigravityTrustUnreadable are the trust
	// guest's two refusing statuses. Neither is 1 or 64, the statuses the
	// container CLI's own failures use, so a failed start can't read as a
	// finding; any status but 0 and these two is inconclusive.
	antigravityTrustFound      = 3
	antigravityTrustUnreadable = 4
	antigravityCreditsFound    = 5
	// antigravityACPUnauthenticated is the ACP error code `session/new`
	// answers signed out with (spike item 6).
	antigravityACPUnauthenticated = -32000
)

// antigravityEgressHosts is the whole egress allowlist of every networked
// Antigravity guest: the token endpoint, the CLI's API host, and the host
// that renews an expired token. Never the update host or the telemetry host
// (images/agent-agy/README.md, Contract for the Daemon), so this list is the
// one place a host is added, and it is never built from configuration.
var antigravityEgressHosts = []string{
	"oauth2.googleapis.com:443",
	"daily-cloudcode-pa.googleapis.com:443",
	"www.googleapis.com:443",
}

// antigravityGuestEnv is every guest's environment before the proxy: the
// home is the volume, and the CLI never updates itself. The image sets no ENV,
// so the launch supplies both.
var antigravityGuestEnv = []string{
	"HOME=" + antigravityHomeTarget,
	"AGY_CLI_DISABLE_AUTO_UPDATE=true",
}

// antigravityTrustScript exits 0 when the settings file is absent or names no
// trustedWorkspaces key, antigravityTrustFound when it names one, and
// antigravityTrustUnreadable when the path is something it can't read as a
// file. It refuses even an empty list: the CLI drops a key set to its default
// (spike item 10), so a written key was written to say something.
var antigravityTrustScript = fmt.Sprintf(`f=%s
[ -e "$f" ] || [ -L "$f" ] || exit 0
[ -f "$f" ] || exit %d
grep -q -F -e trustedWorkspaces -- "$f"
case $? in 0) exit %d ;; 1) exit 0 ;; *) exit %d ;; esac
`, antigravitySettingsFile, antigravityTrustUnreadable, antigravityTrustFound, antigravityTrustUnreadable)

var antigravityRunSettingsScript = fmt.Sprintf(`f=%s
[ -e "$f" ] || [ -L "$f" ] || exit 0
[ -f "$f" ] || exit %d
grep -q -F -e trustedWorkspaces -- "$f"
case $? in 0) exit %d ;; 1) ;; *) exit %d ;; esac
grep -q -F -e useG1Credits -- "$f"
case $? in 0) exit %d ;; 1) exit 0 ;; *) exit %d ;; esac
`, antigravitySettingsFile, antigravityTrustUnreadable, antigravityTrustFound, antigravityTrustUnreadable,
	antigravityCreditsFound, antigravityTrustUnreadable)

// ACP requests the tier guest sends, one per line.
const (
	antigravityACPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize",` +
		`"params":{"protocolVersion":1,"clientCapabilities":{}}}`
	antigravityACPSessionNew = `{"jsonrpc":"2.0","id":2,"method":"session/new",` +
		`"params":{"cwd":"/tmp","mcpServers":[]}}`
)

// AntigravitySignIn is what a sign-in check found. A check that can't tell
// returns ErrAntigravityCheckInconclusive instead. The zero value is invalid.
type AntigravitySignIn string

const (
	AntigravitySignedIn  AntigravitySignIn = "signed_in"
	AntigravitySignedOut AntigravitySignIn = "signed_out"
)

var AllAntigravitySignIns = []AntigravitySignIn{AntigravitySignedIn, AntigravitySignedOut}

func (s AntigravitySignIn) valid() bool {
	switch s {
	case AntigravitySignedIn, AntigravitySignedOut:
		return true
	default:
		return false
	}
}

var (
	// ErrAntigravityCheckInconclusive means a guest ran but its answer
	// matched no known shape. It grants nothing and records nothing.
	ErrAntigravityCheckInconclusive = errors.New("the Antigravity check was inconclusive")
	// ErrAntigravityTrustedWorkspace refuses a home whose settings name a
	// trusted workspace.
	ErrAntigravityTrustedWorkspace = errors.New(
		"the Antigravity home's settings.json names trustedWorkspaces, which would trust every later workspace; " +
			"sign in again without opening the full-screen interface on this home")
	ErrAntigravityCreditsOn = errors.New(
		"the Antigravity home's settings.json names useG1Credits, which lets the CLI spend paid credits; " +
			"turn credits off on this home before a run uses it")
	ErrAntigravitySettingsUnreadable = errors.New("the Antigravity home's settings.json could not be read")
	// ErrAntigravityHomeInUse refuses a home another container mounts.
	ErrAntigravityHomeInUse = errors.New("another container mounts the Antigravity home volume")
)

// AntigravityHome names one Antigravity home volume and the runtime and
// digest-pinned agy image its guests run on.
type AntigravityHome struct {
	Runtime AttachedRuntime
	Image   string
	Volume  string
	// config carries test seams (the proxy's upstream dialer); production
	// leaves it zero.
	config Config
}

func (h AntigravityHome) validate() error {
	if h.Runtime == nil {
		return fmt.Errorf("%w: Antigravity guests need an attaching runtime", ErrInvalidConfig)
	}
	if !digestPinnedImagePattern.MatchString(h.Image) || !cliSafe(h.Image) {
		return fmt.Errorf("%w: the agy image must be a digest-pinned reference", ErrInvalidConfig)
	}
	return validateHomeVolumeName(h.Volume)
}

// rigVolumeName is every volume name a rig recovery may delete.
var rigVolumeName = regexp.MustCompile(wardname.RigVolumePattern())

// validateHomeVolumeName refuses a name the runtime CLI could misparse, one
// past its ID limit, and one in a ward namespace: rig cleanup deletes those,
// and a home must outlive every run.
func validateHomeVolumeName(name string) error {
	if !cliSafe(name) || strings.HasPrefix(name, "-") {
		return fmt.Errorf("%w: the Antigravity home volume name is empty or carries a CLI delimiter", ErrInvalidConfig)
	}
	if err := validateRuntimeResourceName(name); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if rigVolumeName.MatchString(name) {
		return fmt.Errorf("%w: the Antigravity home volume name %q is in a ward namespace that rig cleanup deletes",
			ErrInvalidConfig, name)
	}
	return nil
}

// refuseHomeInUse refuses when any container the runtime lists, in any
// state, mounts the home volume. A writable guest can't attach a volume
// another guest holds, and a sign-in must never run beside a run that reads
// the home. A container the inspect can't see fails closed.
func refuseHomeInUse(ctx context.Context, rt Runtime, volume string) error {
	containers, err := rt.ListContainers(ctx)
	if err != nil {
		return fmt.Errorf("list containers to check the Antigravity home is free: %w", err)
	}
	for _, c := range containers {
		rep, err := rt.Inspect(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("inspect a container to check the Antigravity home is free: %w", err)
		}
		for _, m := range rep.Mounts {
			if m.Source == volume {
				return fmt.Errorf("%w: remove container %q first", ErrAntigravityHomeInUse, c.ID)
			}
		}
	}
	return nil
}

// antigravityGuest is one guest's fixed shape.
type antigravityGuest struct {
	role      string
	label     string
	command   []string
	writable  bool
	networked bool
	terminal  bool
	timeout   time.Duration
}

var (
	antigravitySignInGuest = antigravityGuest{
		role: wardname.AgySignIn, label: "Antigravity sign-in guest",
		command:  []string{antigravityBinary, "acp", "--login"},
		writable: true, networked: true, terminal: true, timeout: antigravitySignInTimeout,
	}
	antigravityTrustGuest = antigravityGuest{
		role: wardname.AgyTrust, label: "Antigravity trust guest",
		command: []string{"/bin/sh", "-c", antigravityTrustScript},
		timeout: antigravityGuestTimeout,
	}
	antigravityRunSettingsGuest = antigravityGuest{
		role: wardname.AgySettings, label: "Antigravity run-settings guest",
		command: []string{"/bin/sh", "-c", antigravityRunSettingsScript},
		timeout: antigravityGuestTimeout,
	}
	antigravityCheckGuest = antigravityGuest{
		role: wardname.AgyCheck, label: "Antigravity sign-in check guest",
		command:   []string{antigravityBinary, "models"},
		networked: true, timeout: antigravityGuestTimeout,
	}
	antigravityTierGuest = antigravityGuest{
		role: wardname.AgyTier, label: "Antigravity tier guest",
		command:   []string{"/usr/bin/timeout", antigravityTierGuestLimit, antigravityBinary, "acp"},
		networked: true, timeout: antigravityGuestTimeout,
	}
)

// antigravityStreams are the streams one guest's start attaches.
type antigravityStreams struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

// SignInAntigravity runs the sign-in guest with the operator's terminal
// attached. The streams go to the runtime CLI as they are; pass the
// process's own *os.File terminal so no Freeside code reads what is typed.
// A nil return means the guest ran and stopped, not that anyone signed in:
// CheckAntigravitySignIn answers that.
func SignInAntigravity(ctx context.Context, home AntigravityHome, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := home.validate(); err != nil {
		return err
	}
	if stdin == nil || stdout == nil {
		return fmt.Errorf("%w: the Antigravity sign-in needs the operator's terminal", ErrInvalidConfig)
	}
	_, err := runAntigravityGuest(ctx, home, antigravitySignInGuest, antigravityStreams{stdin, stdout, stderr})
	return err
}

// CheckAntigravityTrust refuses a home whose settings name trusted
// workspaces, with ErrAntigravityTrustedWorkspace, and returns
// ErrAntigravityCheckInconclusive when it can't tell.
func CheckAntigravityTrust(ctx context.Context, home AntigravityHome) error {
	if err := home.validate(); err != nil {
		return err
	}
	status, err := runAntigravityGuest(ctx, home, antigravityTrustGuest, antigravityStreams{})
	if err != nil {
		return err
	}
	switch status {
	case 0:
		return nil
	case antigravityTrustFound:
		return ErrAntigravityTrustedWorkspace
	}
	return fmt.Errorf("%w: the trust guest exited %d", ErrAntigravityCheckInconclusive, status)
}

func CheckAntigravityRunSettings(ctx context.Context, home AntigravityHome) error {
	if err := home.validate(); err != nil {
		return err
	}
	status, err := runAntigravityGuest(ctx, home, antigravityRunSettingsGuest, antigravityStreams{})
	if err != nil {
		return err
	}
	switch status {
	case 0:
		return nil
	case antigravityTrustFound:
		return ErrAntigravityTrustedWorkspace
	case antigravityCreditsFound:
		return ErrAntigravityCreditsOn
	case antigravityTrustUnreadable:
		return ErrAntigravitySettingsUnreadable
	}
	return fmt.Errorf("%w: the run-settings guest exited %d", ErrAntigravityCheckInconclusive, status)
}

// CheckAntigravitySignIn runs `agy models` on the home, read-only, and reads
// whether the CLI is signed in: status 0 is signed in, and status 1 with the
// CLI's fixed sign-in phrase is signed out. Anything else is
// ErrAntigravityCheckInconclusive. The output is untrusted: it is matched
// against the phrase and dropped, never returned or printed.
func CheckAntigravitySignIn(ctx context.Context, home AntigravityHome) (AntigravitySignIn, error) {
	if err := home.validate(); err != nil {
		return "", err
	}
	output := procbound.NewTailBuffer(antigravityOutputCap)
	// The same writer for both streams: os/exec then serializes its writes.
	status, err := runAntigravityGuest(ctx, home, antigravityCheckGuest, antigravityStreams{stdout: output, stderr: output})
	if err != nil {
		return "", err
	}
	answer := judgeAntigravitySignIn(status, output.Bytes())
	if !answer.valid() {
		return "", fmt.Errorf("%w: the check guest exited %d", ErrAntigravityCheckInconclusive, status)
	}
	return answer, nil
}

// judgeAntigravitySignIn maps a check guest's status and output to its
// answer; the empty answer is inconclusive.
func judgeAntigravitySignIn(status int, output []byte) AntigravitySignIn {
	switch {
	case status == 0:
		return AntigravitySignedIn
	case status == 1 && bytes.Contains(output, []byte(antigravitySignedOutPhrase)):
		return AntigravitySignedOut
	}
	return ""
}

// ReadAntigravityTier opens one ACP session on the home, read-only, and
// returns the plan tier's display name. A session the CLI refuses as
// unauthenticated returns ErrAntigravitySignedOut. Every other failure is a
// fixed reason that never carries the CLI's text. The tier is display text:
// nothing gates on it.
func ReadAntigravityTier(ctx context.Context, home AntigravityHome) (string, error) {
	if err := home.validate(); err != nil {
		return "", err
	}
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	answer := make(chan tierAnswer, 1)
	go func() { answer <- converseTier(stdinW, stdoutR) }()
	_, err := runAntigravityGuest(ctx, home, antigravityTierGuest, antigravityStreams{stdin: stdinR, stdout: stdoutW})
	// Whatever the guest did, end both pipes so the conversation returns.
	_ = stdoutW.Close()
	_ = stdinR.CloseWithError(errors.New("the tier guest stopped"))
	got := <-answer
	if got.err != nil {
		return "", errors.Join(got.err, err)
	}
	if err != nil {
		return "", err
	}
	return got.tier, nil
}

// ErrAntigravitySignedOut is the tier read's answer for a home the CLI
// treats as signed out.
var ErrAntigravitySignedOut = errors.New("the Antigravity CLI is not signed in")

var errAntigravityTierUnread = errors.New("the Antigravity plan tier could not be read")

type tierAnswer struct {
	tier string
	err  error
}

// converseTier sends initialize, waits for its answer, sends session/new, and
// reads the tier from its answer, all within antigravityTierAnswerBudget. It
// closes stdin when done, which ends the CLI's session.
func converseTier(stdin *io.PipeWriter, stdout *io.PipeReader) tierAnswer {
	timer := time.AfterFunc(antigravityTierAnswerBudget, func() {
		_ = stdout.CloseWithError(errAntigravityTierUnread)
		_ = stdin.CloseWithError(errAntigravityTierUnread)
	})
	// Closing stdin ends the CLI's session; the guest's output is then
	// drained to its end, so the runtime's copy never blocks on a reader
	// that left. The order matters: the output ends only once the guest
	// exits, which waits on stdin, and the answer budget no longer applies
	// to a guest that has answered (its own limit still does).
	defer func() {
		_ = stdin.Close()
		timer.Stop()
		_, _ = io.Copy(io.Discard, stdout)
	}()
	lines := bufio.NewReaderSize(io.LimitReader(stdout, antigravityACPOutputCap), antigravityACPLineCap)
	for _, step := range []struct {
		request string
		id      string
	}{{antigravityACPInitialize, "1"}, {antigravityACPSessionNew, "2"}} {
		if _, err := io.WriteString(stdin, step.request+"\n"); err != nil {
			return tierAnswer{err: errAntigravityTierUnread}
		}
		message, err := awaitACPAnswer(lines, step.id)
		if err != nil {
			return tierAnswer{err: err}
		}
		if message.Error != nil {
			if step.id == "2" && message.Error.Code == antigravityACPUnauthenticated {
				return tierAnswer{err: ErrAntigravitySignedOut}
			}
			return tierAnswer{err: errAntigravityTierUnread}
		}
		if step.id == "2" {
			tier, err := decodeAntigravityTier(message.Result)
			return tierAnswer{tier: tier, err: err}
		}
	}
	return tierAnswer{err: errAntigravityTierUnread}
}

type acpMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
}

// awaitACPAnswer reads ACP lines until the answer to id arrives. Every line
// must be one JSON object; notifications and the CLI's own requests carry
// other ids, or none, and are skipped.
func awaitACPAnswer(lines *bufio.Reader, id string) (acpMessage, error) {
	for {
		line, err := lines.ReadSlice('\n')
		if err != nil {
			return acpMessage{}, errAntigravityTierUnread
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var message acpMessage
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &message, strictjson.RejectInvalidUTF8, strictjson.Limit(antigravityACPLineCap),
		); err != nil {
			return acpMessage{}, errAntigravityTierUnread
		}
		if string(message.ID) == id {
			return message, nil
		}
	}
}

// decodeAntigravityTier reads result._meta.antigravity.tier.name, and only
// that, from a session/new answer.
func decodeAntigravityTier(result json.RawMessage) (string, error) {
	var answer struct {
		Meta struct {
			Antigravity struct {
				Tier struct {
					Name string `json:"name"`
				} `json:"tier"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		result, &answer, strictjson.RejectInvalidUTF8, strictjson.Limit(antigravityACPLineCap),
	); err != nil {
		return "", errAntigravityTierUnread
	}
	name := answer.Meta.Antigravity.Tier.Name
	if name == "" || len(name) > antigravityTierNameCap || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errAntigravityTierUnread
	}
	return name, nil
}

// antigravityGuestNames is the container, and the network when the guest is
// networked, that one guest run under the owner slice creates: the names the
// rig's Antigravity shape admits.
func antigravityGuestNames(slice string, guest antigravityGuest) RuntimeResourceNames {
	names := RuntimeResourceNames{
		Containers: []string{wardname.Name(wardname.AntigravityGuestPrefix, slice, guest.role)},
	}
	if guest.networked {
		names.Networks = []string{wardname.Name(wardname.AntigravityGuestPrefix, slice, wardname.Egress)}
	}
	return names
}

// runAntigravityGuest runs one guest through the helper role runner and
// returns its init process's exit status. It creates the guest's network
// and proxy first when the guest is networked, and always tears down what it
// made, proving the container gone before it deletes the network.
func runAntigravityGuest(
	ctx context.Context, home AntigravityHome, guest antigravityGuest, streams antigravityStreams,
) (int, error) {
	cfg := home.config.withDefaults()
	owner, err := newOwnershipLabel()
	if err != nil {
		return 0, err
	}
	slice := owner.Value[:12]
	names := antigravityGuestNames(slice, guest)
	run := &antigravityGuestRun{
		ops: newRuntimeOps(home.Runtime, cfg), rt: home.Runtime, owner: owner,
		labels: append(runLabels("agy-"+slice), owner),
	}
	run.name = names.Containers[0]
	if len(names.Networks) != 0 {
		run.network = names.Networks[0]
	}
	status, runErr := run.run(ctx, cfg, home, guest, streams)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), max(cfg.TeardownTimeout, time.Second))
	defer cancel()
	if cleanupErr := run.teardown(cleanupCtx); cleanupErr != nil {
		return 0, errors.Join(runErr, cleanupErr)
	}
	if runErr != nil {
		return 0, runErr
	}
	return status, nil
}

type antigravityGuestRun struct {
	ops                   runtimeOps
	rt                    AttachedRuntime
	owner                 Label
	labels                []Label
	name, network         string
	container, networkObj objectClaim
	proxy                 *connectProxy
}

func (r *antigravityGuestRun) run(
	ctx context.Context, cfg Config, home AntigravityHome, guest antigravityGuest, streams antigravityStreams,
) (int, error) {
	spec := ContainerSpec{
		Name: r.name, Image: home.Image, Command: slices.Clone(guest.command),
		Env: slices.Clone(antigravityGuestEnv),
		Mounts: []Mount{{
			Type: MountVolume, Source: home.Volume, Target: antigravityHomeTarget, ReadOnly: !guest.writable,
		}},
		Labels: slices.Clone(r.labels), Size: DefaultLaunchSize(LaunchReview), Terminal: guest.terminal,
	}
	if guest.networked {
		r.networkObj.attempted = true
		if err := r.rt.CreateNetwork(ctx, r.network, slices.Clone(r.labels)); err != nil {
			return 0, fmt.Errorf("create %s network: %w", guest.label, err)
		}
		r.networkObj.owned = true
		report, err := r.rt.InspectNetwork(ctx, r.network)
		if err != nil {
			return 0, fmt.Errorf("inspect %s network: %w", guest.label, err)
		}
		if r.networkObj.fingerprint, err = attestHostOnlyNetwork(report, r.network, r.owner, guest.label); err != nil {
			return 0, err
		}
		r.proxy, err = startConnectProxy(
			context.WithoutCancel(ctx), report.IPv4Gateway, report.IPv4Subnet,
			slices.Clone(antigravityEgressHosts), cfg.EgressProxyTimeout, cfg.EgressDialContext, time.Now,
		)
		if err != nil {
			return 0, fmt.Errorf("start %s proxy: %w", guest.label, err)
		}
		spec.Network = r.network
		spec.Env = append(spec.Env, proxyEnvironment(r.proxy.URL())...)
	} else {
		spec.NetworkDisabled = true
	}
	var status int
	err := r.ops.runHelperRole(ctx, helperRole{
		spec: spec, label: guest.label, claim: &r.container, owner: r.owner,
		check: CheckTeardown, class: LaunchReview, timeout: antigravityStoppedWait,
		verify: func(rep InspectReport) error { return verifyAntigravityGuestAllowlist(rep, spec) },
		startAttached: func(ctx context.Context) error {
			startCtx, cancel := context.WithTimeout(ctx, guest.timeout)
			defer cancel()
			var err error
			status, err = r.rt.StartAttached(startCtx, r.name, streams.stdin, streams.stdout, streams.stderr)
			return err
		},
	})
	return status, err
}

// teardown removes the guest's container, proving it absent, then closes
// the proxy and deletes the network. While the container may still exist
// the network is left alone, since the runtime refuses to delete a network a
// container uses, and the error names both and how to remove them. The
// lineup probe retries its reap because an export can stall the runtime; no
// guest exports, so one reap is enough.
func (r *antigravityGuestRun) teardown(ctx context.Context) error {
	var errs []error
	if r.container.attempted {
		if err := r.ops.reapUnlistedContainer(ctx, r.name, r.container, r.owner); err != nil {
			errs = append(errs, fmt.Errorf("remove Antigravity guest %s: %w", r.name, err))
		}
		if err := r.ops.verifyContainerAbsent(ctx, r.name, r.container, r.owner, CheckTeardown); err != nil {
			if r.proxy != nil {
				errs = append(errs, r.proxy.Close())
			}
			return errors.Join(append([]error{antigravityGuestLeftBehind(r.name, r.network)}, append(errs, err)...)...)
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

// guestLeftBehindError marks a guest that may still mount the home, so a
// caller that tolerates a guest's own failure, as the tier read does, still
// fails on it.
type guestLeftBehindError struct{ error }

func (e guestLeftBehindError) Unwrap() error { return e.error }

// antigravityGuestLeftBehind is the teardown error of a guest that could not
// prove its container gone. Its text is fixed apart from the guest's own
// names. Deleting the container leaves the home volume, which it only
// mounted, in place.
func antigravityGuestLeftBehind(container, network string) error {
	if network == "" {
		return guestLeftBehindError{failf(CheckTeardown,
			"Antigravity guest %s was left behind: teardown could not prove it gone; "+
				"remove it with `container delete --force %s`", container, container)}
	}
	return guestLeftBehindError{failf(CheckTeardown,
		"Antigravity guest %s and network %s were left behind: teardown could not prove the container gone; "+
			"remove both with `container delete --force %s`, then `container network delete %s`",
		container, network, container, network)}
}

// verifyAntigravityGuestAllowlist is a guest's pre-start inspection: exactly
// the spec's image, command, environment, one home mount at its declared
// access, pseudo-terminal, network, and size, with no SSH forwarding and no
// publication. A report that omits the terminal field fails, since the
// sign-in guest's terminal and every other guest's lack of one are part of
// what was approved.
func verifyAntigravityGuestAllowlist(rep InspectReport, spec ContainerSpec) error {
	const c = CheckControlPlaneIsolation
	switch {
	case rep.ID != spec.Name:
		return failf(c, "Antigravity guest inspection identified the wrong container")
	case !rep.AllowlistFieldsObserved:
		return failf(c, "Antigravity guest inspection omitted required configuration")
	case rep.State != StateStopped:
		return failf(c, "Antigravity guest was not observed stopped before execution")
	case !sameImage(spec.Image, rep.ImageReference):
		return failf(c, "Antigravity guest inspection reported the wrong image")
	case rep.WorkingDirectory != "/":
		return failf(c, "Antigravity guest working directory is not the fixed image root")
	case !slices.Equal(rep.Command, spec.Command):
		return failf(c, "Antigravity guest inspection reported the wrong command")
	case !sameEnvironment(rep.Env, append([]string{fixedContainerPathEnv}, spec.Env...)):
		return failf(c, "Antigravity guest inspection reported a different environment")
	case !sameMounts(rep.Mounts, spec.Mounts):
		return failf(CheckCredentialSeparation, "Antigravity guest inspection reported a different mount topology")
	case !rep.TerminalObserved || rep.Terminal != spec.Terminal:
		return failf(c, "Antigravity guest inspection reported a different terminal setting")
	case rep.SSH:
		return failf(c, "Antigravity guest has SSH forwarding configured")
	case len(rep.PublishedSockets) > 0 || len(rep.PublishedPorts) > 0:
		return failf(c, "Antigravity guest has a publication configured")
	case !rep.NetworksObserved:
		return failf(c, "Antigravity guest inspection omitted its network attachments")
	case spec.NetworkDisabled && rep.NetworkAttachmentCount != 0:
		return failf(c, "networkless Antigravity guest has a network attachment")
	case !spec.NetworkDisabled && !slices.Equal(rep.Networks, []string{spec.Network}):
		return failf(c, "Antigravity guest inspection reported a different network attachment")
	case !realizedSize(rep, spec.Size):
		return failf(c, "Antigravity guest inspection reported a different CPU or memory size")
	}
	return nil
}
