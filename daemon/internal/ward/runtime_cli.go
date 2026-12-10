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

type CLIRuntime struct {
	bin string
}

func NewCLIRuntime(binPath string) *CLIRuntime {
	if resolved, err := osexec.LookPath(binPath); err == nil {
		binPath = resolved
	}
	return &CLIRuntime{bin: binPath}
}

var _ Runtime = (*CLIRuntime)(nil)

func (c *CLIRuntime) Version(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "--version")
	if err != nil {
		return "", fmt.Errorf("container runtime version: %w", err)
	}
	return ParseRuntimeVersion(out)
}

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
	appleContainerIDLimit = 64
	maxRuntimeOutput      = 16 << 20
)

func (c *CLIRuntime) run(ctx context.Context, args ...string) ([]byte, error) {
	stdout := procbound.NewTailBuffer(maxRuntimeOutput)
	stderr := procbound.NewTailBuffer(maxRuntimeReadStderr)
	cmd := osexec.CommandContext(ctx, c.bin, args...) //nolint:gosec // bin is operator-configured; caller fields reach argv only through the fail-closed spec phrasing above
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	started := time.Now()
	if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
		wrapped := fmt.Errorf("container %s: %w", contextEndedOperation(ctx, args[0], started), err)
		var exit *osexec.ExitError
		if ctx.Err() == nil && errors.As(err, &exit) && exit.Exited() {
			return nil, &runtimeReadExit{err: wrapped, stderr: stderr.Bytes()}
		}
		return nil, wrapped
	}
	if stdout.Truncated() {
		return nil, fmt.Errorf("container %s: stdout exceeded the %d-byte cap", args[0], maxRuntimeOutput)
	}
	return stdout.Bytes(), nil
}

func (c *CLIRuntime) runDiscard(ctx context.Context, reportStderr bool, args ...string) error {
	return c.runTo(ctx, io.Discard, reportStderr, args...)
}

func (c *CLIRuntime) runTo(ctx context.Context, stdout io.Writer, reportStderr bool, args ...string) error {
	cmd := osexec.CommandContext(ctx, c.bin, args...) //nolint:gosec // bin is operator-configured; caller fields reach argv only through the fail-closed spec phrasing above
	return runPrepared(ctx, cmd, stdout, reportStderr, args[0])
}

const maxRuntimeReadStderr = 512

var errRuntimeReadExited = errors.New("container CLI read exited non-zero")

type runtimeReadExit struct {
	err    error
	stderr []byte
}

func (e *runtimeReadExit) Error() string { return e.err.Error() }

func (e *runtimeReadExit) Unwrap() error { return e.err }

func (e *runtimeReadExit) Is(target error) bool { return target == errRuntimeReadExited }

func runtimeReadStderr(err error) []byte {
	var exit *runtimeReadExit
	if errors.As(err, &exit) {
		return exit.stderr
	}
	return nil
}

var errStderrTruncated = errors.New("stderr truncated")

func runPrepared(ctx context.Context, cmd *osexec.Cmd, stdout io.Writer, reportStderr bool, operation string) error {
	cmd.Stdout = stdout
	started := time.Now()
	if !reportStderr {
		cmd.Stderr = io.Discard
		if err := procbound.Run(cmd, procbound.DefaultWaitDelay); err != nil {
			return fmt.Errorf("container %s: %w", contextEndedOperation(ctx, operation, started), err)
		}
		return nil
	}
	const maxStderr = 512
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
	return c.runDiscard(ctx, false, args...)
}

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
	args = slices.Insert(args, 3, ReservationLabelArgs(ctx)...)
	return c.runDiscard(ctx, false, args...)
}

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
		args = append(args, "--network", "none")
	} else if spec.Network != "" {
		if !cliSafe(spec.Network) || strings.HasPrefix(spec.Network, "-") {
			return nil, fmt.Errorf("refusing to create container %q with an unsafe network name", spec.Name)
		}
		args = append(args, "--network", spec.Network)
	} else {
		return nil, fmt.Errorf("refusing to create container %q without an explicit network", spec.Name)
	}
	if spec.Terminal {
		args = append(args, "--tty")
	}
	args = append(args, "--", spec.Image)
	args = append(args, spec.Command...)
	return args, nil
}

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

func (c *CLIRuntime) BootLog(ctx context.Context, id string) ([]byte, error) {
	return c.run(ctx, "logs", "--boot", id)
}

func (c *CLIRuntime) Stats(ctx context.Context, id string) (ContainerStats, error) {
	out, err := c.run(ctx, "stats", "--format", "json", "--no-stream", id)
	if err != nil {
		return ContainerStats{}, err
	}
	return decodeStats(out, id)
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
	return c.runTo(ctx, dest, false, "export", id)
}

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
	Environment      *[]string `json:"environment"`
	Terminal         *bool     `json:"terminal"`
}

type cliNetworkAttachment struct {
	Network string `json:"network"`
}

type cliImage struct {
	Reference string `json:"reference"`
}

type cliConfiguration struct {
	ID               string                  `json:"id"`
	CreationDate     string                  `json:"creationDate"`
	Image            *cliImage               `json:"image"`
	Labels           *map[string]string      `json:"labels"`
	Mounts           []cliMount              `json:"mounts"`
	InitProcess      cliInitProcess          `json:"initProcess"`
	SSH              *bool                   `json:"ssh"`
	PublishedPorts   *[]json.RawMessage      `json:"publishedPorts"`
	PublishedSockets *[]json.RawMessage      `json:"publishedSockets"`
	Networks         *[]cliNetworkAttachment `json:"networks"`
	Resources        *cliResources           `json:"resources"`
}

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
	if ctrs[0].ID != id {
		return InspectReport{}, fmt.Errorf("inspect %q returned a report with a mismatched identity", id)
	}
	if ctrs[0].Configuration.ID != id {
		return InspectReport{}, fmt.Errorf("inspect %q returned a configuration with a mismatched identity", id)
	}
	return ctrs[0].toReport(), nil
}

type cliStats struct {
	ID               string  `json:"id"`
	MemoryUsageBytes *uint64 `json:"memoryUsageBytes"`
	MemoryLimitBytes *uint64 `json:"memoryLimitBytes"`
	BlockReadBytes   *uint64 `json:"blockReadBytes"`
	CPUUsageUsec     *uint64 `json:"cpuUsageUsec"`
}

func decodeStats(out []byte, id string) (ContainerStats, error) {
	if err := RejectDuplicateJSONKeys(out); err != nil {
		return ContainerStats{}, fmt.Errorf("decode stats output for %q: invalid JSON structure", id)
	}
	var entries []cliStats
	if err := json.Unmarshal(out, &entries); err != nil {
		return ContainerStats{}, fmt.Errorf("decode stats output for %q: %w", id, err)
	}
	if len(entries) != 1 {
		return ContainerStats{}, fmt.Errorf("stats %q returned %d containers, want 1", id, len(entries))
	}
	e := entries[0]
	if e.ID != id {
		return ContainerStats{}, fmt.Errorf("stats %q returned a report with a mismatched identity", id)
	}
	stats := ContainerStats{ID: e.ID}
	if e.MemoryUsageBytes != nil {
		stats.MemoryUsageBytes, stats.MemoryUsageObserved = *e.MemoryUsageBytes, true
	}
	if e.MemoryLimitBytes != nil {
		stats.MemoryLimitBytes, stats.MemoryLimitObserved = *e.MemoryLimitBytes, true
	}
	if e.BlockReadBytes != nil {
		stats.BlockReadBytes, stats.BlockReadObserved = *e.BlockReadBytes, true
	}
	if e.CPUUsageUsec != nil {
		stats.CPUUsageUsec, stats.CPUUsageObserved = *e.CPUUsageUsec, true
	}
	return stats, nil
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
		if c.ID == "" {
			return nil, fmt.Errorf("container list entry %d has no id", i)
		}
		if c.Configuration.ID != c.ID {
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
