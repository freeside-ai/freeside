package cordon

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	CheckAgentCLIPin = "agent CLI pin"
	CheckCodexCLIPin = "Codex CLI pin"
)

const pinRemedy = "if its vendor updated it, freesided settings refresh-cordon pins the installed build and proves it again"

func (b *Backend) pinRefusal() error {
	c := b.cfg
	if err := c.checkAgentPin(); err != nil {
		if c.launcherPin {
			return failure(CheckAgentCLIPin, "%v", err)
		}
		return failure(CheckAgentCLIPin, "%v; %s", err, pinRemedy)
	}
	if c.CodexCLI != "" {
		if err := c.checkCodexPin(); err != nil {
			return failure(CheckCodexCLIPin, "%v; %s", err, pinRemedy)
		}
	}
	return nil
}

type Pins struct {
	AgentCLI       string `json:"agent_cli"`
	AgentCLISHA256 string `json:"agent_cli_sha256"`
	CodexCLI       string `json:"codex_cli,omitempty"`
	CodexCLISHA256 string `json:"codex_cli_sha256,omitempty"`
}

func (b *Backend) Pins() Pins {
	return Pins{
		AgentCLI: cmp.Or(b.cfg.agentSource, b.cfg.AgentCLI), AgentCLISHA256: b.cfg.AgentCLISHA256,
		CodexCLI: cmp.Or(b.cfg.codexSource, b.cfg.CodexCLI), CodexCLISHA256: b.cfg.CodexCLISHA256,
	}
}

const (
	anthropicTeamID = "Q6L2SF6YDW"
	openAITeamID    = "2DC432GLL2"
)

type PinSource struct {
	Name, Link, Root string
	Signed           func(path string) error
	WatchTop         string
}

func ClaudePinSource(home string) PinSource {
	return PinSource{
		Name:   "the agent CLI",
		Link:   filepath.Join(home, ".local", "bin", "claude"),
		Root:   filepath.Join(home, ".local", "share", "claude", "versions"),
		Signed: vendorSignature(anthropicTeamID, "com.anthropic.claude-code"),
	}
}

func CodexPinSource() PinSource {
	return PinSource{
		Name: "the Codex CLI", Link: "/opt/homebrew/bin/codex", Root: "/opt/homebrew/Caskroom/codex",
		Signed: vendorSignature(openAITeamID, "codex"),
	}
}

var ErrSignatureRefused = errors.New("the build does not carry its vendor's signature")

var errSignatureUnchecked = errors.New("codesign didn't finish its check")

type signatureRefusal struct{ error }

func signatureFailure(shown, cause error) error {
	if errors.Is(cause, errSignatureUnchecked) {
		return shown
	}
	return signatureRefusal{shown}
}

func (signatureRefusal) Is(target error) bool { return target == ErrSignatureRefused }

func (r signatureRefusal) Unwrap() error { return r.error }

type PinDiscovery struct {
	Pins   Pins
	builds []verifiedBuild
}

type verifiedBuild struct {
	source PinSource
	path   string
	digest string
	held   []os.FileInfo
}

func DiscoverPins(claude PinSource, codex *PinSource) (PinDiscovery, error) {
	var d PinDiscovery
	if err := d.verify(claude, &d.Pins.AgentCLI, &d.Pins.AgentCLISHA256); err != nil {
		return PinDiscovery{}, err
	}
	if strings.Contains(filepath.Dir(d.Pins.AgentCLI), ":") {
		return PinDiscovery{}, fmt.Errorf("agent CLI directory cannot be a PATH entry: %q", d.Pins.AgentCLI)
	}
	if codex != nil {
		if err := d.verify(*codex, &d.Pins.CodexCLI, &d.Pins.CodexCLISHA256); err != nil {
			return PinDiscovery{}, err
		}
	}
	if err := d.Recheck(); err != nil {
		return PinDiscovery{}, err
	}
	return d, nil
}

func (d PinDiscovery) Recheck() error {
	for _, b := range d.builds {
		if current, err := filepath.EvalSymlinks(b.source.Link); err != nil || current != b.path {
			return fmt.Errorf("%q changed while the build was checked; run the refresh again", b.source.Link)
		}
		current, err := pathAncestry(b.path, b.source.WatchTop)
		if err != nil || !sameAncestry(b.held, current) {
			return fmt.Errorf("%q changed while it was read; run the refresh again once its update finishes", b.path)
		}
	}
	return nil
}

func (d *PinDiscovery) verify(s PinSource, target, hash *string) error {
	if s.Signed == nil {
		return fmt.Errorf("%s has no vendor signature to check", s.Name)
	}
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return fmt.Errorf("find %s's install root: %q", s.Name, err.Error())
	}
	path, err := filepath.EvalSymlinks(s.Link)
	if err != nil {
		return fmt.Errorf("find the build %q names: %q", s.Link, err.Error())
	}
	if path == root || !within(path, root) {
		return fmt.Errorf("%q names %q, which is outside %s's install root %q", s.Link, path, s.Name, root)
	}
	held, err := pathAncestry(path, s.WatchTop)
	if err != nil {
		return fmt.Errorf("inspect %q: %q", path, err.Error())
	}
	*target = path
	digest, err := signedFileSHA256(path, held[0], s.Signed)
	if err != nil {
		shown := fmt.Errorf("read %s's installed build %q: %q", s.Name, path, err.Error())
		if errors.Is(err, ErrSignatureRefused) {
			return signatureRefusal{shown}
		}
		return shown
	}
	d.builds = append(d.builds, verifiedBuild{source: s, path: path, digest: digest, held: held})
	*hash = digest
	return nil
}

func signedFileSHA256(path string, expected os.FileInfo, signed func(string) error) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: a build inside its vendor's install root
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() || before.Mode().Perm()&0o111 == 0 || unix.Access(path, unix.X_OK) != nil {
		return "", fmt.Errorf("%s is not an executable file", path)
	}
	if before.Size() > maxCLISize {
		return "", fmt.Errorf("%q exceeds the CLI size limit of %d bytes", path, maxCLISize)
	}
	changed := fmt.Errorf("%s changed while it was read; run the refresh again once its update finishes", path)
	if !sameInstant(before, expected) {
		return "", changed
	}
	if err := signed(path); err != nil {
		return "", signatureFailure(fmt.Errorf("%s does not carry its vendor's signature: %w", path, err), err)
	}
	digest, err := copyAndHash(f, before.Size(), io.Discard)
	if err != nil {
		return "", err
	}
	after, err := f.Stat()
	if err != nil {
		return "", err
	}
	if after.Size() != before.Size() || !sameInstant(before, after) {
		return "", changed
	}
	return digest, nil
}

func pathAncestry(path, watchTop string) ([]os.FileInfo, error) {
	var ancestry []os.FileInfo
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		ancestry = append(ancestry, info)
		if p == watchTop || p == filepath.Dir(p) {
			return ancestry, nil
		}
	}
}

func sameAncestry(a, b []os.FileInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameInstant(a[i], b[i]) {
			return false
		}
	}
	return true
}

func sameInstant(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && sameChangeTime(a, b)
}
