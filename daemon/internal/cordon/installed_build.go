package cordon

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

var (
	ErrVersionUnreadable = errors.New("the CLI's version can't be read")
	ErrPrerelease        = errors.New("the CLI is a prerelease")
)

func VendorPinSource(vendor domain.AgentVendor, home string) (PinSource, error) {
	switch vendor {
	case domain.AgentVendorClaude:
		return ClaudePinSource(home), nil
	case domain.AgentVendorCodex:
		return CodexPinSource(), nil
	case domain.AgentVendorAntigravity:
	}
	return PinSource{}, fmt.Errorf("the cordon has no install source for vendor %q", vendor)
}

type InstalledBuild struct {
	Vendor domain.AgentVendor
	Pin    domain.CordonPin

	source    PinSource
	discovery PinDiscovery
}

func FindInstalledBuild(vendor domain.AgentVendor, source PinSource) (InstalledBuild, error) {
	if root, err := filepath.EvalSymlinks(source.Root); err == nil {
		source.WatchTop = root
	}
	b := InstalledBuild{Vendor: vendor, source: source}
	if err := b.discovery.verify(source, &b.Pin.Path, &b.Pin.SHA256); err != nil {
		return b, err
	}
	if vendor == domain.AgentVendorCodex {
		b.discovery.Pins.CodexCLI, b.discovery.Pins.CodexCLISHA256 = b.Pin.Path, b.Pin.SHA256
	} else {
		b.discovery.Pins.AgentCLI, b.discovery.Pins.AgentCLISHA256 = b.Pin.Path, b.Pin.SHA256
	}
	if strings.Contains(filepath.Dir(b.Pin.Path), ":") {
		return b, fmt.Errorf("CLI directory cannot be a PATH entry: %q", b.Pin.Path)
	}
	return b, b.Recheck()
}

func (b InstalledBuild) Recheck() error { return b.discovery.Recheck() }

func (b InstalledBuild) Retain(stateDir string) (RetainedCLI, error) {
	retain := b.discovery.RetainClaude
	if b.Vendor == domain.AgentVendorCodex {
		retain = b.discovery.RetainCodex
	}
	if err := retain(stateDir); err != nil {
		return RetainedCLI{}, err
	}
	r, err := RetainedBuild(stateDir, b.Vendor, b.Pin, b.source)
	if err != nil {
		return RetainedCLI{}, err
	}
	return r, errors.Join(r.Authenticate(), b.Recheck())
}

type RetainedCLI struct {
	Path   string
	Vendor domain.AgentVendor
	Pin    domain.CordonPin

	state   string
	signed  func(string) error
	confine func(r RetainedCLI, root string) []string
}

func RetainedBuild(
	stateDir string, vendor domain.AgentVendor, pin domain.CordonPin, source PinSource,
) (RetainedCLI, error) {
	state, err := resolveExisting("the daemon's state directory", stateDir)
	if err != nil {
		return RetainedCLI{}, err
	}
	if err := pin.Validate(); err != nil {
		return RetainedCLI{}, err
	}
	r := RetainedCLI{Vendor: vendor, Pin: pin, state: state, signed: source.Signed, confine: versionSandbox}
	switch vendor {
	case domain.AgentVendorClaude:
		r.Path = retainedClaudePath(state, pin.SHA256, retainedClaudeBundled(state, pin.SHA256, pin.Path))
	case domain.AgentVendorCodex:
		r.Path = retainedCodexPath(state, pin.SHA256)
	case domain.AgentVendorAntigravity:
	}
	if r.Path == "" {
		return RetainedCLI{}, fmt.Errorf("the cordon keeps no CLI for vendor %q", vendor)
	}
	return r, nil
}

func (r RetainedCLI) Build() string {
	if app, bundled := claudeBundle(r.Path); bundled {
		return app
	}
	return r.Path
}

func (r RetainedCLI) Intact() error {
	if r.Vendor == domain.AgentVendorClaude {
		return Config{AgentCLI: r.Path, AgentCLISHA256: r.Pin.SHA256, agentSigned: r.signed}.checkRetainedClaude()
	}
	return checkRetained(r.Path, r.Pin.SHA256)
}

func (r RetainedCLI) Authenticate() error {
	if err := r.Intact(); err != nil {
		return err
	}
	if r.signed == nil {
		return signatureRefusal{errors.New("the build has no vendor signature to check")}
	}
	if err := r.signed(r.Path); err != nil {
		return signatureFailure(fmt.Errorf("the retained build is unsigned: %w", err), err)
	}
	return nil
}

//go:embed version.sb
var versionProfile string

const (
	versionTimeout     = 30 * time.Second
	versionOutputLimit = 256
)

func versionSandbox(r RetainedCLI, root string) []string {
	return []string{
		sandboxExec, "-D", "CLI=" + r.Path, "-D", "BUILD=" + r.Build(), "-D", "ROOT=" + root, "-p", versionProfile, "--",
	}
}

func (r RetainedCLI) Version(ctx context.Context) (version domain.CLIVersion, err error) {
	if err := r.Intact(); err != nil {
		return domain.CLIVersion{}, err
	}
	root, err := os.MkdirTemp(r.state, "cordon-version-")
	if err != nil {
		return domain.CLIVersion{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	argv := slices.Concat(r.confine(r, root), []string{r.Path, "--version"})
	cmd := osexec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: an intact digest-pinned CLI and a fixed argument
	cmd.Dir = root
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + root, "TMPDIR=" + root, "CLAUDE_CONFIG_DIR=" + root,
		CodexHomeVariable + "=" + root, "DISABLE_AUTOUPDATER=1",
	}
	stdout := procbound.NewTailBuffer(versionOutputLimit)
	cmd.Stdout = stdout
	if err := procbound.Run(cmd, time.Second); err != nil {
		var exited *osexec.ExitError
		if ctx.Err() == nil && errors.As(err, &exited) {
			err = fmt.Errorf("%w: %w", ErrVersionUnreadable, err)
		}
		return domain.CLIVersion{}, fmt.Errorf("run the CLI's --version: %w", err)
	}
	if stdout.Truncated() {
		return domain.CLIVersion{}, fmt.Errorf("%w: its output is too long", ErrVersionUnreadable)
	}
	return parseVersionOutput(r.Vendor, string(stdout.Bytes()))
}

var (
	claudeVersionOutput = regexp.MustCompile(`^([0-9A-Za-z.+-]+) \(Claude Code\)\n$`)
	codexVersionOutput  = regexp.MustCompile(`^codex-cli ([0-9A-Za-z.+-]+)\n$`)
	suffixedVersion     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+[-+]`)
)

func parseVersionOutput(vendor domain.AgentVendor, output string) (domain.CLIVersion, error) {
	grammar := claudeVersionOutput
	if vendor == domain.AgentVendorCodex {
		grammar = codexVersionOutput
	}
	match := grammar.FindStringSubmatch(output)
	if match == nil {
		return domain.CLIVersion{}, fmt.Errorf("%w from %q", ErrVersionUnreadable, output)
	}
	if suffixedVersion.MatchString(match[1]) {
		return domain.CLIVersion{}, fmt.Errorf("%w: %s", ErrPrerelease, match[1])
	}
	version, err := domain.ParseCLIVersion(match[1])
	if err != nil {
		return domain.CLIVersion{}, fmt.Errorf("%w: %w", ErrVersionUnreadable, err)
	}
	return version, nil
}
