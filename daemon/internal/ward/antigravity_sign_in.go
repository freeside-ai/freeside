package ward

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

const (
	antigravityHomeTarget         = "/root"
	antigravityBinary             = "/usr/local/bin/agy"
	antigravitySettingsFile       = antigravityHomeTarget + "/.gemini/antigravity-cli/settings.json"
	antigravitySignInTimeout      = 20 * time.Minute
	antigravityGuestTimeout       = 2 * time.Minute
	antigravityStoppedWait        = time.Minute
	antigravityTierAnswerBudget   = 30 * time.Second
	antigravityTierGuestLimit     = "45"
	antigravityOutputCap          = 64 << 10
	antigravityACPLineCap         = 64 << 10
	antigravityACPOutputCap       = 1 << 20
	antigravityTierNameCap        = 128
	antigravitySignedOutPhrase    = "Please sign in"
	antigravityTrustFound         = 3
	antigravityTrustUnreadable    = 4
	antigravityCreditsFound       = 5
	antigravityACPUnauthenticated = -32000
)

var antigravityEgressHosts = []string{
	"oauth2.googleapis.com:443",
	"daily-cloudcode-pa.googleapis.com:443",
	"www.googleapis.com:443",
}

var antigravityGuestEnv = []string{
	"HOME=" + antigravityHomeTarget,
	"AGY_CLI_DISABLE_AUTO_UPDATE=true",
}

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

const (
	antigravityACPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize",` +
		`"params":{"protocolVersion":1,"clientCapabilities":{}}}`
	antigravityACPSessionNew = `{"jsonrpc":"2.0","id":2,"method":"session/new",` +
		`"params":{"cwd":"/tmp","mcpServers":[]}}`
)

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
	ErrAntigravityCheckInconclusive = errors.New("the Antigravity check was inconclusive")
	ErrAntigravityTrustedWorkspace  = errors.New(
		"the Antigravity home's settings.json names trustedWorkspaces, which would trust every later workspace; " +
			"sign in again without opening the full-screen interface on this home")
	ErrAntigravityCreditsOn = errors.New(
		"the Antigravity home's settings.json names useG1Credits, which lets the CLI spend paid credits; " +
			"turn credits off on this home before a run uses it")
	ErrAntigravitySettingsUnreadable = errors.New("the Antigravity home's settings.json could not be read")
	ErrAntigravityHomeInUse          = errors.New("another container mounts the Antigravity home volume")
)

type AntigravityHome struct {
	Runtime   AttachedRuntime
	Image     string
	Volume    string
	config    Config
	authorize RuntimeResourceAuthorizer
	release   RuntimeResourceReleaser
	logger    *slog.Logger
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

var rigVolumeName = regexp.MustCompile(wardname.RigVolumePattern())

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

type antigravityStreams struct {
	stdin          io.Reader
	stdout, stderr io.Writer
}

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

func CheckAntigravitySignIn(ctx context.Context, home AntigravityHome) (AntigravitySignIn, error) {
	if err := home.validate(); err != nil {
		return "", err
	}
	output := procbound.NewTailBuffer(antigravityOutputCap)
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

func judgeAntigravitySignIn(status int, output []byte) AntigravitySignIn {
	switch {
	case status == 0:
		return AntigravitySignedIn
	case status == 1 && bytes.Contains(output, []byte(antigravitySignedOutPhrase)):
		return AntigravitySignedOut
	}
	return ""
}

func ReadAntigravityTier(ctx context.Context, home AntigravityHome) (string, error) {
	if err := home.validate(); err != nil {
		return "", err
	}
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	answer := make(chan tierAnswer, 1)
	go func() { answer <- converseTier(stdinW, stdoutR) }()
	_, err := runAntigravityGuest(ctx, home, antigravityTierGuest, antigravityStreams{stdin: stdinR, stdout: stdoutW})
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

var ErrAntigravitySignedOut = errors.New("the Antigravity CLI is not signed in")

var errAntigravityTierUnread = errors.New("the Antigravity plan tier could not be read")

type tierAnswer struct {
	tier string
	err  error
}

func converseTier(stdin *io.PipeWriter, stdout *io.PipeReader) tierAnswer {
	timer := time.AfterFunc(antigravityTierAnswerBudget, func() {
		_ = stdout.CloseWithError(errAntigravityTierUnread)
		_ = stdin.CloseWithError(errAntigravityTierUnread)
	})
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

func antigravityGuestNames(slice string, guest antigravityGuest) RuntimeResourceNames {
	names := RuntimeResourceNames{
		Containers: []string{wardname.Name(wardname.AntigravityGuestPrefix, slice, guest.role)},
	}
	if guest.networked {
		names.Networks = []string{wardname.Name(wardname.AntigravityGuestPrefix, slice, wardname.Egress)}
	}
	return names
}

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
	if home.authorize != nil {
		if err := home.authorize(ctx, names); err != nil {
			return 0, err
		}
	}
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
	releaseAfterClose(ctx, home.Runtime, home.release, max(cfg.TeardownTimeout, time.Second), home.logger,
		"agy-"+slice, names)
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

type guestLeftBehindError struct{ error }

func (e guestLeftBehindError) Unwrap() error { return e.error }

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
