package ward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

// CLIRuntime is the Runtime over the Apple container CLI (the reference
// runtime, release 1.1.0). It is the package's only os/exec user. It runs
// the CLI on the host — the control plane stays outside every VM (check 2's
// structural half) — and its decoding maps unknown mount kinds and states
// through verbatim, so downstream verification rejects what it does not
// know instead of never seeing it.
type CLIRuntime struct {
	bin string
}

// NewCLIRuntime returns a CLIRuntime invoking binPath (usually the absolute
// path to the container CLI).
func NewCLIRuntime(binPath string) *CLIRuntime {
	if resolved, err := osexec.LookPath(binPath); err == nil {
		binPath = resolved
	}
	return &CLIRuntime{bin: binPath}
}

var _ Runtime = (*CLIRuntime)(nil)

// Version reads the runtime version the budget's per-VM overhead is recorded
// against, as "apple-container <version>".
func (c *CLIRuntime) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "--version")
	if err != nil {
		return "", fmt.Errorf("container runtime version: %w", err)
	}
	return ParseRuntimeVersion(out)
}

// ParseRuntimeVersion reads `container --version` output, "container CLI
// version 1.1.0 (build: release, commit: 5973b9c)" on 1.1.0. Output in any
// other shape fails rather than guessing a version the overhead table might
// match.
func ParseRuntimeVersion(out []byte) (string, error) {
	const prefix = "container CLI version "
	line := strings.TrimSpace(string(out))
	rest, ok := strings.CutPrefix(line, prefix)
	version, _, _ := strings.Cut(rest, " ")
	if !ok || version == "" || strings.ContainsFunc(version, unicode.IsSpace) {
		return "", fmt.Errorf("container runtime version: unrecognized output %q", line)
	}
	return "apple-container " + version, nil
}

const (
	// appleContainerIDLimit is the maximum byte length Apple container 1.1.0
	// accepts for container, volume, and network IDs. Creation fails locally at
	// this boundary so a deterministic overlength name cannot enter a retry loop.
	appleContainerIDLimit = 64
	// maxRuntimeOutput bounds the stdout buffered from a JSON-producing runtime
	// call. Honest inspect/list output is far smaller; the cap stops a wedged or
	// hostile runtime returning an unbounded stream from exhausting daemon memory
	// before decoding — the stdout analogue of the stderr and archive bounds.
	maxRuntimeOutput = 16 << 20
)

// run executes a JSON-producing CLI call (list/inspect) and returns its stdout,
// capped so a wedged runtime cannot exhaust memory. Stderr is withheld from the
// error: unlike the mutation calls on the gate's own deterministic names, these
// enumerate or inspect objects beyond the gate's control, so a runtime/XPC
// message could name a user-created object, and this error is wrapped into
// ConformanceFailure.Reason, which must carry no runtime-observed identity. It
// fails closed if the command produced more than the cap rather than decoding a
// truncated stream.
func (c *CLIRuntime) run(ctx context.Context, args ...string) ([]byte, error) {
	stdout := procbound.NewTailBuffer(maxRuntimeOutput)
	if err := c.runTo(ctx, stdout, false, args...); err != nil {
		return nil, err
	}
	if stdout.Truncated() {
		return nil, fmt.Errorf("container %s: stdout exceeded the %d-byte cap", args[0], maxRuntimeOutput)
	}
	return stdout.Bytes(), nil
}

// runDiscard executes a CLI call whose stdout is ignored, draining it to
// io.Discard rather than buffering output that is thrown away. reportStderr
// keeps the bounded stderr tail for diagnosis only for mutations on the gate's
// own deterministic names (volume/container create-with-name is the exception:
// its stderr may echo an argument carrying an explicit environment credential).
// Calls that touch objects beyond those names (list/inspect/export) withhold
// stderr entirely, since a runtime message could name a foreign object and the
// error reaches ConformanceFailure.Reason.
func (c *CLIRuntime) runDiscard(ctx context.Context, reportStderr bool, args ...string) error {
	return c.runTo(ctx, io.Discard, reportStderr, args...)
}

func (c *CLIRuntime) runTo(ctx context.Context, stdout io.Writer, reportStderr bool, args ...string) error {
	cmd := osexec.CommandContext(ctx, c.bin, args...) //nolint:gosec // bin is operator-configured; caller fields reach argv only through the fail-closed spec phrasing above
	return runPrepared(ctx, cmd, stdout, reportStderr, args[0])
}

// errStderrTruncated marks a runtime error whose reported stderr lost its
// start to the bound. A caller that classifies the runtime's message by its
// first, top-level line must treat such an error as inconclusive: what is
// left may begin with a nested error instead.
var errStderrTruncated = errors.New("stderr truncated")

// runPrepared runs cmd, which must have been built on ctx. A call that fails
// after ctx ended names how long it ran and ctx's cause, so a call the budget
// killed under load reads as a timeout rather than a runtime defect (#3337).
// That detail is message text only: the chain still holds just the exec error
// (and errStderrTruncated), because callers classify by context.DeadlineExceeded.
func runPrepared(ctx context.Context, cmd *osexec.Cmd, stdout io.Writer, reportStderr bool, operation string) error {
	cmd.Stdout = stdout
	started := time.Now()
	if !reportStderr {
		// A redacted call never reports stderr (it may echo a caller-supplied
		// credential), so drain it rather than buffering bytes that are thrown
		// away — an unbounded buffer would be a memory-exhaustion vector.
		cmd.Stderr = io.Discard
		if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
			return fmt.Errorf("container %s: %w", contextEndedOperation(ctx, operation, started), err)
		}
		return nil
	}
	const maxStderr = 512
	// The bound keeps stderr's end, where the runtime prints why the call
	// failed, so a noisy or wedged runtime cannot grow it without limit.
	stderr := procbound.NewTailBuffer(maxStderr)
	cmd.Stderr = stderr
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		operation := contextEndedOperation(ctx, operation, started)
		msg := strings.TrimSpace(string(stderr.Bytes()))
		if stderr.Truncated() {
			return fmt.Errorf("container %s: %w: %w: ...%s", operation, err, errStderrTruncated, msg)
		}
		return fmt.Errorf("container %s: %w: %s", operation, err, msg)
	}
	return nil
}

// contextEndedOperation returns operation unchanged while ctx is live, and
// otherwise adds how long the call ran and why ctx ended. A process killed
// under a live context (by the OS, say) gets no deadline wording. The cause
// reaches the redacted branch and ConformanceFailure.Reason, so every cause a
// runtime call's context can carry must be fixed text, never a runtime's or
// a credential's.
func contextEndedOperation(ctx context.Context, operation string, started time.Time) string {
	if ctx.Err() == nil {
		return operation
	}
	return fmt.Sprintf("%s: ran %s before its context ended (%v)",
		operation, time.Since(started).Round(100*time.Millisecond), context.Cause(ctx))
}

func (c *CLIRuntime) CreateVolume(ctx context.Context, name string, sizeMB int64, labels []Label) error {
	if err := validateRuntimeResourceName(name); err != nil {
		return err
	}
	args := []string{"volume", "create", "-s", fmt.Sprintf("%dM", sizeMB)}
	for _, l := range labels {
		args = append(args, "--label", l.Key+"="+l.Value)
	}
	args = append(args, name)
	return c.runDiscard(ctx, true, args...)
}

func (c *CLIRuntime) CreateNetwork(ctx context.Context, name string, labels []Label) error {
	if err := validateRuntimeResourceName(name); err != nil {
		return err
	}
	args := []string{"network", "create", "--internal"}
	for _, l := range labels {
		args = append(args, "--label", l.Key+"="+l.Value)
	}
	args = append(args, name)
	return c.runDiscard(ctx, true, args...)
}

func (c *CLIRuntime) DeleteNetwork(ctx context.Context, name string) error {
	return c.runDiscard(ctx, true, "network", "delete", name)
}

func (c *CLIRuntime) ListNetworks(ctx context.Context) ([]NetworkSummary, error) {
	out, err := c.run(ctx, "network", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	return decodeNetworkList(out)
}

func (c *CLIRuntime) InspectNetwork(ctx context.Context, name string) (NetworkReport, error) {
	out, err := c.run(ctx, "network", "inspect", name)
	if err != nil {
		return NetworkReport{}, err
	}
	return decodeNetworkInspect(out, name)
}

func (c *CLIRuntime) DeleteVolume(ctx context.Context, name string) error {
	return c.runDiscard(ctx, true, "volume", "delete", name)
}

func (c *CLIRuntime) ListVolumes(ctx context.Context) ([]VolumeSummary, error) {
	out, err := c.run(ctx, "volume", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	return decodeVolumeList(out)
}

func (c *CLIRuntime) InspectVolume(ctx context.Context, name string) (VolumeSummary, error) {
	out, err := c.run(ctx, "volume", "inspect", name)
	if err != nil {
		return VolumeSummary{}, err
	}
	return decodeVolumeInspect(out, name)
}

func (c *CLIRuntime) CopyIntoContainer(ctx context.Context, id, hostDir, targetDir string) error {
	args, err := copyArgs(id, hostDir, targetDir)
	if err != nil {
		return err
	}
	// Stderr is withheld: it echoes the daemon-side path on failure, and this
	// error reaches a ConformanceFailure.Reason, which never carries the host's
	// layout.
	return c.runDiscard(ctx, false, args...)
}

// copyArgs phrases one host-to-container copy as CLI arguments.
//
// The CLI addresses the container side as <container>:<path>, so a ':' in any
// argument could reparse it into a different container's path; a leading '-'
// would be parsed as an option. Both are refused rather than escaped, matching
// how createContainerArgs treats a mount-option delimiter. The canonical
// subcommand name is used rather than the `cp` alias, so the phrasing does not
// depend on an alias surviving a runtime upgrade.
//
// Refusals name which argument was wrong but never repeat its value. The host
// directory is a daemon-side path, and these errors are wrapped into a
// ConformanceFailure.Reason, which does not carry the host's layout; naming the
// argument is enough to debug a refusal.
func copyArgs(id, hostDir, targetDir string) ([]string, error) {
	for _, f := range []struct{ name, value string }{
		{"container id", id}, {"host directory", hostDir}, {"target directory", targetDir},
	} {
		if !copyPathSafe(f.value) {
			return nil, fmt.Errorf("copy %s carries a container-reference delimiter or control character", f.name)
		}
		if strings.HasPrefix(f.value, "-") {
			return nil, fmt.Errorf("copy %s would be parsed as an option", f.name)
		}
	}
	if !cleanAbs(hostDir) {
		return nil, errors.New("copy host directory is not a clean absolute non-root path")
	}
	if !cleanAbs(targetDir) {
		return nil, errors.New("copy target directory is not a clean absolute non-root path")
	}
	return []string{"copy", hostDir, id + ":" + targetDir}, nil
}

func (c *CLIRuntime) CreateContainer(ctx context.Context, spec ContainerSpec) error {
	args, err := createContainerArgs(spec)
	if err != nil {
		return err
	}
	// After "create --name <name>", before the image: a container created
	// under a daemon reservation carries its label, so a later start can
	// prove the work's containers gone.
	args = slices.Insert(args, 3, ReservationLabelArgs(ctx)...)
	return c.runDiscard(ctx, false, args...)
}

// createContainerArgs phrases a spec as CLI arguments. Named volumes are the
// only mount kind the gate emits; a host bind (or any other kind) is refused
// outright, since Apple container 1.1.0 rejects single-file bind sources and no
// ward role delivers host state by bind after #591.
func createContainerArgs(spec ContainerSpec) ([]string, error) {
	if err := validateRuntimeResourceName(spec.Name); err != nil {
		return nil, err
	}
	if err := spec.Size.validate(); err != nil {
		return nil, fmt.Errorf("refusing to create container %q: %w", spec.Name, err)
	}
	args := []string{"create", "--name", spec.Name}
	args = append(args, SizeArgs(spec.Size)...)
	for _, l := range spec.Labels {
		args = append(args, "--label", l.Key+"="+l.Value)
	}
	for _, m := range spec.Mounts {
		if m.Type != MountVolume {
			return nil, fmt.Errorf("refusing to create container %q with non-volume mount type %q at %q",
				spec.Name, m.Type, m.Target)
		}
		// A comma or control character in a field would let the CLI parse an
		// injected mount option; refuse to phrase it rather than escape it.
		if !cliSafe(m.Source) || !cliSafe(m.Target) {
			return nil, fmt.Errorf("refusing to create container %q: mount field for target %q carries a CLI delimiter",
				spec.Name, m.Target)
		}
		if !cleanAbs(m.Target) {
			return nil, fmt.Errorf("refusing to create container %q with an unclean mount target", spec.Name)
		}
		mount := fmt.Sprintf("type=%s,source=%s,target=%s", m.Type, m.Source, m.Target)
		if m.ReadOnly {
			mount += ",readonly"
		}
		args = append(args, "--mount", mount)
	}
	for _, e := range spec.Env {
		// A bare `--env key` makes the CLI inherit the host value; require an
		// explicit key=value so no host credential is pulled into the VM.
		if envInherits(e) {
			return nil, fmt.Errorf("refusing to create container %q with host-inheriting env entry",
				spec.Name)
		}
		args = append(args, "--env", e)
	}
	if spec.NetworkDisabled && spec.Network != "" {
		return nil, fmt.Errorf("refusing to create container %q with contradictory network settings", spec.Name)
	}
	if spec.NetworkDisabled {
		// Apple container 1.1.0's public no-network sentinel produces an empty
		// configuration.networks attachment set. The pre-start inspect verifies
		// that realized state before any exporter payload executes.
		args = append(args, "--network", "none")
	} else if spec.Network != "" {
		if !cliSafe(spec.Network) || strings.HasPrefix(spec.Network, "-") {
			return nil, fmt.Errorf("refusing to create container %q with an unsafe network name", spec.Name)
		}
		args = append(args, "--network", spec.Network)
	} else {
		return nil, fmt.Errorf("refusing to create container %q without an explicit network", spec.Name)
	}
	// Terminate option parsing before the positional image and command: a
	// dash-prefixed image (e.g. "--mount") or command word would otherwise be
	// reparsed as a create option, realizing a mount/SSH topology outside the
	// validated spec. Everything after "--" is positional. The other CLI
	// methods take only gate-generated identifiers (validated RunID-derived
	// names, internal temp paths), so this is the one argv site fed
	// caller-supplied positionals.
	if spec.Terminal {
		// Only the pseudo-terminal is part of the created container: Apple
		// container 1.1.0 stores it as initProcess.terminal, which inspect
		// reports back for the allowlist. Whether stdin is relayed is a
		// property of the start (StartAttached), not of the container.
		args = append(args, "--tty")
	}
	args = append(args, "--", spec.Image)
	args = append(args, spec.Command...)
	return args, nil
}

// SizeArgs declares a container's CPU cap and memory limit. Apple container
// 1.1.0 takes memory with a unit suffix at 1 MiB granularity; without these
// flags it applies its own default of 4 CPUs and 1 GiB.
func SizeArgs(s ContainerSize) []string {
	return []string{"--cpus", fmt.Sprint(s.CPUs), "--memory", fmt.Sprintf("%dM", s.MemoryMiB)}
}

func validateRuntimeResourceName(name string) error {
	if len(name) > appleContainerIDLimit {
		return fmt.Errorf("refusing to create runtime resource with a %d-byte ID; maximum is %d",
			len(name), appleContainerIDLimit)
	}
	return nil
}

func (c *CLIRuntime) StartContainer(ctx context.Context, id string) error {
	return c.runDiscard(ctx, true, "start", id)
}

var _ AttachedRuntime = (*CLIRuntime)(nil)

// StartAttached runs `container start --attach`, adding `--interactive` when
// stdin is set. On Apple container 1.1.0 an attached start relays the init
// process's streams and then exits with that process's exit status, so the
// status is the CLI's own: exit 0 can only come from the guest. A nonzero
// status is ambiguous, because the CLI's own failures also exit nonzero, so
// a caller gives no nonzero status a meaning that grants anything.
//
// The streams go to the CLI child as given: an *os.File (the operator's
// terminal) is handed over as a descriptor and never read by Freeside, and
// the CLI puts a terminal in raw mode for a container created with Terminal.
// No stderr is buffered into the error, since it is the caller's stream.
func (c *CLIRuntime) StartAttached(
	ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer,
) (int, error) {
	args := []string{"start", "--attach"}
	if stdin != nil {
		args = append(args, "--interactive")
	}
	args = append(args, id)
	cmd := osexec.CommandContext(ctx, c.bin, args...) //nolint:gosec // bin is operator-configured; id is a gate-generated name
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout, cmd.Stderr = discardIfNil(stdout), discardIfNil(stderr)
	started := time.Now()
	var err error
	if _, terminal := stdin.(*os.File); terminal {
		// A child reading the terminal must stay in the terminal's foreground
		// process group, or its first read stops it (SIGTTIN). So this start
		// keeps the caller's group instead of procbound's own one, and
		// cancellation kills the CLI child alone. That is enough: the guest
		// runs in its VM, not under this child, and the ward's teardown stops
		// and deletes the container whatever the child left.
		cmd.WaitDelay = procbound.DefaultWaitDelay
		err = cmd.Run()
	} else {
		err = procbound.Run(cmd, procbound.DefaultWaitDelay)
	}
	if err == nil {
		return 0, nil
	}
	var exit *osexec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.Exited() {
		return exit.ExitCode(), nil
	}
	return 0, fmt.Errorf("container %s: %w", contextEndedOperation(ctx, "start", started), err)
}

func discardIfNil(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

func (c *CLIRuntime) StopContainer(ctx context.Context, id string) error {
	return c.runDiscard(ctx, true, "stop", id)
}

func (c *CLIRuntime) Inspect(ctx context.Context, id string) (InspectReport, error) {
	out, err := c.run(ctx, "inspect", id)
	if err != nil {
		return InspectReport{}, err
	}
	return decodeInspect(out, id)
}

// BootLog returns the container's boot log, which carries the guest kernel's
// messages. Stderr is withheld like every read: the error can reach a
// conformance reason.
func (c *CLIRuntime) BootLog(ctx context.Context, id string) ([]byte, error) {
	return c.run(ctx, "logs", "--boot", id)
}

func (c *CLIRuntime) DeleteContainer(ctx context.Context, id string) error {
	return c.runDiscard(ctx, true, "delete", id)
}

func (c *CLIRuntime) ListContainers(ctx context.Context) ([]ContainerSummary, error) {
	out, err := c.run(ctx, "list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	return decodeContainerList(out)
}

func (c *CLIRuntime) ExportRootFS(ctx context.Context, id string, dest io.Writer, _ int64) error {
	// Omit --output so the CLI copies its completed archive to stdout, where
	// the caller-owned Writer enforces the gate's exact byte cap. Apple
	// container 1.1.0 first asks its already-running XPC service to materialize
	// a private temp archive; a resource limit on this CLI child would not
	// constrain that separate writer and must not be represented as doing so.
	// Stderr is withheld (false): a failed export can reference a foreign object
	// recycled into the name, and this error reaches ConformanceFailure.Reason.
	return c.runTo(ctx, dest, false, "export", id)
}

// ExecRead runs `container exec --user 0:0 <id> <argv>...`. It passes no
// --env, --env-file, -i, or -t, so the process gets no stdin, no terminal,
// and no environment beyond the container's own. Stdout is capped on the
// host: output past maxBytes fails the call instead of returning a prefix.
// Stderr is withheld (false) because it can carry guest bytes, and this
// error reaches the daemon's log.
func (c *CLIRuntime) ExecRead(ctx context.Context, id string, argv []string, maxBytes int) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("container exec: empty argv")
	}
	if maxBytes < 0 {
		return nil, errors.New("container exec: negative output cap")
	}
	stdout := &execReadCap{limit: maxBytes}
	args := append([]string{"exec", "--user", "0:0", id}, argv...)
	if err := c.runTo(ctx, stdout, false, args...); err != nil {
		return nil, err
	}
	if stdout.exceeded {
		return nil, fmt.Errorf("container exec: stdout exceeded the %d-byte cap", maxBytes)
	}
	return stdout.buf.Bytes(), nil
}

// execReadCap keeps at most limit bytes and records whether more arrived. It
// keeps accepting writes past the limit, discarding them, so the process is
// never blocked on a full pipe; the caller fails the call on exceeded.
type execReadCap struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (w *execReadCap) Write(p []byte) (int, error) {
	room := w.limit - w.buf.Len()
	if len(p) > room {
		w.exceeded = true
		w.buf.Write(p[:room])
		return len(p), nil
	}
	w.buf.Write(p)
	return len(p), nil
}

// The 1.1.0 JSON shapes, pinned by the decode fixtures under testdata/. Only
// the fields the gate reads are decoded; everything else is ignored by
// construction and re-verified by the checks that consume these reports.

type cliVolumeType struct {
	Name string `json:"name"`
}

type cliMount struct {
	Destination string                     `json:"destination"`
	Options     []string                   `json:"options"`
	Source      string                     `json:"source"`
	Type        map[string]json.RawMessage `json:"type"`
}

type cliInitProcess struct {
	Executable       string    `json:"executable"`
	Arguments        *[]string `json:"arguments"`
	WorkingDirectory *string   `json:"workingDirectory"`
	// Pointer so an absent environment key is distinguishable from an
	// explicitly empty one: the allowlist must observe the field, not
	// assume clean when the CLI shape drifts.
	Environment *[]string `json:"environment"`
	// Terminal is a pointer for the same reason: a role that requires a
	// pseudo-terminal, or its absence, must see the field reported.
	Terminal *bool `json:"terminal"`
}

type cliNetworkAttachment struct {
	Network string `json:"network"`
}

// cliImage decodes configuration.image. Only reference is consumed: it carries
// the pinned @sha256 digest trust binds to. The sibling descriptor.digest is
// the runtime's resolved (arch-dependent) digest, unpredictable from the spec,
// so it is intentionally not decoded and its presence in the JSON is ignored.
type cliImage struct {
	Reference string `json:"reference"`
}

type cliConfiguration struct {
	ID           string             `json:"id"`
	CreationDate string             `json:"creationDate"`
	Image        *cliImage          `json:"image"`
	Labels       *map[string]string `json:"labels"`
	Mounts       []cliMount         `json:"mounts"`
	InitProcess  cliInitProcess     `json:"initProcess"`
	// Pointers for the same reason as Environment: check 4's allowlist inputs
	// must be observed, so an absent field fails closed rather than reading
	// as "no SSH / no publications".
	SSH              *bool                   `json:"ssh"`
	PublishedPorts   *[]json.RawMessage      `json:"publishedPorts"`
	PublishedSockets *[]json.RawMessage      `json:"publishedSockets"`
	Networks         *[]cliNetworkAttachment `json:"networks"`
	Resources        *cliResources           `json:"resources"`
}

// cliResources is the declared size as the runtime realized it. Pointers so
// an omitted field proves nothing rather than reading as zero.
type cliResources struct {
	CPUs          *int   `json:"cpus"`
	MemoryInBytes *int64 `json:"memoryInBytes"`
}

type cliStatus struct {
	State string `json:"state"`
}

type cliContainer struct {
	Configuration cliConfiguration `json:"configuration"`
	ID            string           `json:"id"`
	Status        cliStatus        `json:"status"`
}

type cliVolume struct {
	Name         string             `json:"name"`
	CreationDate string             `json:"creationDate"`
	Labels       *map[string]string `json:"labels"`
}

type cliVolumeEntry struct {
	Configuration cliVolume `json:"configuration"`
	ID            string    `json:"id"`
}

// RejectDuplicateJSONKeys rejects ambiguous runtime evidence before the
// typed decoders apply encoding/json's last-value-wins behavior. The CLI
// output is already byte-capped by run, so this structural pass is also
// resource-bounded.
func RejectDuplicateJSONKeys(out []byte) error {
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := checkJSONValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("runtime JSON contains more than one top-level value")
		}
		return err
	}
	return nil
}

func checkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("runtime JSON object key is not a string")
			}
			folded := foldJSONKey(key)
			if _, duplicate := seen[folded]; duplicate {
				return errors.New("runtime JSON object contains a duplicate key")
			}
			seen[folded] = struct{}{}
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim('}') {
			return errors.New("runtime JSON object is not terminated")
		}
	case '[':
		for dec.More() {
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim(']') {
			return errors.New("runtime JSON array is not terminated")
		}
	default:
		return errors.New("runtime JSON contains an unexpected delimiter")
	}
	return nil
}

// foldJSONKey mirrors encoding/json's case-insensitive struct-field matching:
// every rune is reduced to the smallest member of its Unicode simple-fold
// set. Keys that would target the same Go field therefore collide here even
// when their spelling or case differs.
func foldJSONKey(key string) string {
	var out strings.Builder
	out.Grow(len(key))
	for _, r := range key {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				r = next
				break
			}
			r = next
		}
		out.WriteRune(r)
	}
	return out.String()
}

// toMount maps one CLI mount to the seam vocabulary. The type field is a
// single-key object; "volume" carries the volume name, "virtiofs" is a host
// bind. Anything else — including a malformed multi-key object — maps to an
// invalid MountType verbatim, so verification fails closed on it.
func (m cliMount) toMount() Mount {
	out := Mount{Target: m.Destination}
	var sawRO, sawRW bool
	for _, o := range m.Options {
		switch o {
		case "ro":
			sawRO = true
		case "rw":
			sawRW = true
		}
	}
	// A mount reporting both ro and rw proves neither access, so ro's mere
	// presence must not read as read-only. Record the conflict and let the
	// allowlist checks fail closed on it (sameMounts for the writer, an explicit
	// case for the exporter).
	out.ReadOnly = sawRO && !sawRW
	out.AccessConflict = sawRO && sawRW
	keys := make([]string, 0, len(m.Type))
	for k := range m.Type {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	switch {
	case len(keys) == 1 && keys[0] == "volume":
		var v cliVolumeType
		if err := json.Unmarshal(m.Type["volume"], &v); err == nil && v.Name != "" {
			out.Type = MountVolume
			out.Source = v.Name
			return out
		}
		out.Type = MountType("volume/unnamed")
	case len(keys) == 1 && keys[0] == "virtiofs":
		out.Type = MountBind
		out.Source = m.Source
	default:
		out.Type = MountType(strings.Join(keys, "+"))
	}
	return out
}

// allowlistFieldsPresent reports whether every security-relevant pre-start
// inspect field was actually present in the JSON. A drifted or partial report
// (renamed/omitted keys) must not read as an explicit clean report.
func (c cliContainer) allowlistFieldsPresent() bool {
	return c.Configuration.Image != nil &&
		c.Configuration.Image.Reference != "" &&
		c.Configuration.InitProcess.Executable != "" &&
		c.Configuration.InitProcess.Arguments != nil &&
		c.Configuration.InitProcess.WorkingDirectory != nil &&
		c.Configuration.InitProcess.Environment != nil &&
		c.Configuration.SSH != nil &&
		c.Configuration.PublishedPorts != nil &&
		c.Configuration.PublishedSockets != nil &&
		c.Configuration.Networks != nil
}

func (c cliContainer) toReport() InspectReport {
	rep := InspectReport{
		ID:                      c.ID,
		State:                   ContainerState(c.Status.State),
		CreationDate:            c.Configuration.CreationDate,
		AllowlistFieldsObserved: c.allowlistFieldsPresent(),
		LabelsObserved:          c.Configuration.Labels != nil,
		NetworksObserved:        c.Configuration.Networks != nil,
	}
	if c.Configuration.Image != nil {
		rep.ImageReference = c.Configuration.Image.Reference
	}
	if c.Configuration.InitProcess.Executable != "" {
		rep.Command = append(rep.Command, c.Configuration.InitProcess.Executable)
	}
	if c.Configuration.InitProcess.Arguments != nil {
		rep.Command = append(rep.Command, (*c.Configuration.InitProcess.Arguments)...)
	}
	if c.Configuration.InitProcess.WorkingDirectory != nil {
		rep.WorkingDirectory = *c.Configuration.InitProcess.WorkingDirectory
	}
	if c.Configuration.InitProcess.Environment != nil {
		rep.Env = append(rep.Env, (*c.Configuration.InitProcess.Environment)...)
	}
	if c.Configuration.InitProcess.Terminal != nil {
		rep.Terminal = *c.Configuration.InitProcess.Terminal
		rep.TerminalObserved = true
	}
	if c.Configuration.SSH != nil {
		rep.SSH = *c.Configuration.SSH
	}
	if c.Configuration.Labels != nil {
		for k, value := range *c.Configuration.Labels {
			rep.Labels = append(rep.Labels, Label{Key: k, Value: value})
		}
		sort.Slice(rep.Labels, func(i, j int) bool { return rep.Labels[i].Key < rep.Labels[j].Key })
	}
	for _, m := range c.Configuration.Mounts {
		rep.Mounts = append(rep.Mounts, m.toMount())
	}
	if c.Configuration.PublishedSockets != nil {
		for _, p := range *c.Configuration.PublishedSockets {
			rep.PublishedSockets = append(rep.PublishedSockets, string(p))
		}
	}
	if c.Configuration.PublishedPorts != nil {
		for _, p := range *c.Configuration.PublishedPorts {
			rep.PublishedPorts = append(rep.PublishedPorts, string(p))
		}
	}
	if c.Configuration.Networks != nil {
		for _, attachment := range *c.Configuration.Networks {
			rep.Networks = append(rep.Networks, attachment.Network)
		}
		rep.NetworkAttachmentCount = len(rep.Networks)
	}
	if r := c.Configuration.Resources; r != nil && r.CPUs != nil && r.MemoryInBytes != nil {
		rep.CPUs = *r.CPUs
		rep.MemoryBytes = *r.MemoryInBytes
		rep.ResourcesObserved = true
	}
	return rep
}

type cliNetworkConfiguration struct {
	Name         string             `json:"name"`
	CreationDate string             `json:"creationDate"`
	Mode         string             `json:"mode"`
	Labels       *map[string]string `json:"labels"`
}

type cliNetworkStatus struct {
	IPv4Gateway string `json:"ipv4Gateway"`
	IPv4Subnet  string `json:"ipv4Subnet"`
}

type cliNetworkResource struct {
	ID            string                  `json:"id"`
	Configuration cliNetworkConfiguration `json:"configuration"`
	Status        cliNetworkStatus        `json:"status"`
}

func (n cliNetworkResource) toReport() NetworkReport {
	mode := NetworkMode(n.Configuration.Mode)
	if mode == "hostOnly" {
		mode = NetworkHostOnly
	}
	out := NetworkReport{NetworkSummary: NetworkSummary{
		Name:           n.ID,
		Mode:           mode,
		CreationDate:   n.Configuration.CreationDate,
		LabelsObserved: n.Configuration.Labels != nil,
	}, IPv4Gateway: n.Status.IPv4Gateway, IPv4Subnet: n.Status.IPv4Subnet}
	if n.Configuration.Labels != nil {
		for key, value := range *n.Configuration.Labels {
			out.Labels = append(out.Labels, Label{Key: key, Value: value})
		}
		sort.Slice(out.Labels, func(i, j int) bool { return out.Labels[i].Key < out.Labels[j].Key })
	}
	return out
}

func decodeNetworkList(out []byte) ([]NetworkSummary, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return nil, errors.New("decode network list output: invalid JSON structure")
	}
	var resources []cliNetworkResource
	if err := json.Unmarshal(out, &resources); err != nil {
		return nil, fmt.Errorf("decode network list output: %w", err)
	}
	if resources == nil {
		return nil, errors.New("decode network list output: output is null, want an array")
	}
	result := make([]NetworkSummary, 0, len(resources))
	for _, resource := range resources {
		if resource.ID == "" || resource.ID != resource.Configuration.Name {
			return nil, errors.New("decode network list output: inconsistent network identity")
		}
		report := resource.toReport()
		result = append(result, report.NetworkSummary)
	}
	return result, nil
}

func decodeNetworkInspect(out []byte, name string) (NetworkReport, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return NetworkReport{}, fmt.Errorf("decode network inspect output for %q: invalid JSON structure", name)
	}
	var resources []cliNetworkResource
	if err := json.Unmarshal(out, &resources); err != nil {
		return NetworkReport{}, fmt.Errorf("decode network inspect output for %q: %w", name, err)
	}
	if len(resources) != 1 {
		return NetworkReport{}, fmt.Errorf("network inspect %q returned %d networks, want 1", name, len(resources))
	}
	if resources[0].ID == "" || resources[0].ID != resources[0].Configuration.Name {
		return NetworkReport{}, fmt.Errorf("network inspect %q returned inconsistent identity", name)
	}
	report := resources[0].toReport()
	return report, nil
}

// decodeInspect decodes `container inspect` output: an array with exactly
// one element for a single-ID query.
func decodeInspect(out []byte, id string) (InspectReport, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return InspectReport{}, fmt.Errorf("decode inspect output for %q: invalid JSON structure", id)
	}
	var ctrs []cliContainer
	if err := json.Unmarshal(out, &ctrs); err != nil {
		return InspectReport{}, fmt.Errorf("decode inspect output for %q: %w", id, err)
	}
	if len(ctrs) != 1 {
		return InspectReport{}, fmt.Errorf("inspect %q returned %d containers, want 1", id, len(ctrs))
	}
	// The report is only trustworthy if it is for the requested container: a
	// missing or mismatched id would let checks 3 and 4 act on the wrong (or
	// unidentified) object's state and mounts while the requested name is
	// started/deleted/exported. Fail closed, matching the list decoders.
	if ctrs[0].ID != id {
		// The observed id is untrusted CLI output that could carry a copied
		// credential in a foreign object's name; keep the reason categorical
		// so it cannot reach ConformanceFailure.Reason as credential material.
		return InspectReport{}, fmt.Errorf("inspect %q returned a report with a mismatched identity", id)
	}
	// The image, command, mounts, environment, SSH, and publications check 4 reads all live
	// under configuration, so its identity must match too: a report cannot
	// carry the requested top-level id but another object's configuration.
	if ctrs[0].Configuration.ID != id {
		return InspectReport{}, fmt.Errorf("inspect %q returned a configuration with a mismatched identity", id)
	}
	// Preserve allowlist-field presence in the report instead of rejecting it
	// here. Check 4 requires the complete exporter shape; teardown ownership
	// recovery needs only the independently verified identity and labels and
	// must still work for a partially created container.
	return ctrs[0].toReport(), nil
}

func decodeContainerList(out []byte) ([]ContainerSummary, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return nil, errors.New("decode container list: invalid JSON structure")
	}
	var ctrs []cliContainer
	if err := json.Unmarshal(out, &ctrs); err != nil {
		return nil, fmt.Errorf("decode container list: %w", err)
	}
	if ctrs == nil {
		return nil, errors.New("decode container list: output is null, want an array")
	}
	summaries := make([]ContainerSummary, len(ctrs))
	for i, c := range ctrs {
		// An entry with no id cannot be matched against the run's names, so
		// the absence proofs (verifyContainerAbsent, teardown) would silently
		// treat an unidentified survivor as absent; fail closed instead. The
		// configuration id must agree, so a report cannot present one identity
		// at the top level and another in the body.
		if c.ID == "" {
			return nil, fmt.Errorf("container list entry %d has no id", i)
		}
		if c.Configuration.ID != c.ID {
			// Both ids are untrusted CLI output; report the entry position, not
			// the observed names, so a copied credential in a foreign row's
			// identity cannot reach ConformanceFailure.Reason.
			return nil, fmt.Errorf("container list entry %d id disagrees with its configuration id", i)
		}
		labels := []Label(nil)
		if c.Configuration.Labels != nil {
			labels = make([]Label, 0, len(*c.Configuration.Labels))
			for k, val := range *c.Configuration.Labels {
				labels = append(labels, Label{Key: k, Value: val})
			}
		}
		sort.Slice(labels, func(a, b int) bool { return labels[a].Key < labels[b].Key })
		summaries[i] = ContainerSummary{
			ID: c.ID, State: ContainerState(c.Status.State), Labels: labels,
			LabelsObserved: c.Configuration.Labels != nil,
			CreationDate:   c.Configuration.CreationDate,
		}
	}
	return summaries, nil
}

// decodeVolumeInspect decodes `container volume inspect` output: an array
// with exactly one element for a single-name query, in the same entry shape
// as the volume listing. The identity rules mirror decodeInspect: the report
// is evidence only when both its top-level id and configuration name equal
// the requested name, so ownership recovery cannot act on another volume's
// labels or fingerprint.
func decodeVolumeInspect(out []byte, name string) (VolumeSummary, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return VolumeSummary{}, fmt.Errorf("decode volume inspect output for %q: invalid JSON structure", name)
	}
	var vols []cliVolumeEntry
	if err := json.Unmarshal(out, &vols); err != nil {
		return VolumeSummary{}, fmt.Errorf("decode volume inspect output for %q: %w", name, err)
	}
	if len(vols) != 1 {
		return VolumeSummary{}, fmt.Errorf("volume inspect %q returned %d volumes, want 1", name, len(vols))
	}
	if vols[0].ID != name {
		// The observed id is untrusted CLI output that could carry a copied
		// credential in a foreign object's name; keep the reason categorical
		// so it cannot reach ConformanceFailure.Reason as credential material.
		return VolumeSummary{}, fmt.Errorf("volume inspect %q returned a report with a mismatched identity", name)
	}
	if vols[0].Configuration.Name != name {
		return VolumeSummary{}, fmt.Errorf("volume inspect %q returned a configuration with a mismatched name", name)
	}
	v := vols[0]
	labels := []Label(nil)
	if v.Configuration.Labels != nil {
		labels = make([]Label, 0, len(*v.Configuration.Labels))
		for k, val := range *v.Configuration.Labels {
			labels = append(labels, Label{Key: k, Value: val})
		}
	}
	sort.Slice(labels, func(a, b int) bool { return labels[a].Key < labels[b].Key })
	return VolumeSummary{
		Name: v.Configuration.Name, Labels: labels,
		LabelsObserved: v.Configuration.Labels != nil,
		CreationDate:   v.Configuration.CreationDate,
	}, nil
}

func decodeVolumeList(out []byte) ([]VolumeSummary, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return nil, errors.New("decode volume list: invalid JSON structure")
	}
	var vols []cliVolumeEntry
	if err := json.Unmarshal(out, &vols); err != nil {
		return nil, fmt.Errorf("decode volume list: %w", err)
	}
	if vols == nil {
		return nil, errors.New("decode volume list: output is null, want an array")
	}
	summaries := make([]VolumeSummary, len(vols))
	for i, v := range vols {
		// An unnamed volume cannot be matched in the teardown sweep, so a
		// nameless survivor would pass as reaped; fail closed instead. The
		// top-level id must agree with the name, so a survivor cannot keep an
		// id that names the workspace while its configuration name drifts out
		// of the teardown match.
		if v.Configuration.Name == "" {
			return nil, fmt.Errorf("volume list entry %d has no name", i)
		}
		if v.ID != v.Configuration.Name {
			return nil, fmt.Errorf("volume list entry %d id disagrees with its configuration name", i)
		}
		labels := []Label(nil)
		if v.Configuration.Labels != nil {
			labels = make([]Label, 0, len(*v.Configuration.Labels))
			for k, val := range *v.Configuration.Labels {
				labels = append(labels, Label{Key: k, Value: val})
			}
		}
		sort.Slice(labels, func(a, b int) bool { return labels[a].Key < labels[b].Key })
		summaries[i] = VolumeSummary{
			Name: v.Configuration.Name, Labels: labels,
			LabelsObserved: v.Configuration.Labels != nil,
			CreationDate:   v.Configuration.CreationDate,
		}
	}
	return summaries, nil
}
