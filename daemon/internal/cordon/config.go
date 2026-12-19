package cordon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var ErrInvalidConfig = errors.New("cordon: invalid configuration")

type Config struct {
	RunsRoot          string
	Home              string
	OwnerClaudeConfig string
	Projects          string
	ProtectedRoots    []string
	UserTemp          string
	UserCache         string
	ReservedPorts     []int
	AgentCLI          string
	agentSource       string
	agentBundled      bool
	launcherPin       bool
	agentSigned       func(path string) error
	AgentCLISHA256    string
	CodexCLI          string
	CodexCLISHA256    string
	codexSource       string
	Path              []string
	StallLimit        time.Duration
	EndGrace          time.Duration
	EndProofTimeout   time.Duration
}

func (c Config) validate() error {
	single := []struct{ name, path string }{
		{"RunsRoot", c.RunsRoot},
		{"Home", c.Home},
		{"OwnerClaudeConfig", c.OwnerClaudeConfig},
		{"Projects", c.Projects},
		{"UserTemp", c.UserTemp},
		{"UserCache", c.UserCache},
	}
	for _, f := range single {
		if err := resolvedPath(f.path); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrInvalidConfig, f.name, err)
		}
	}
	if err := c.resolvedAgentCLI(); err != nil {
		return fmt.Errorf("%w: AgentCLI: %w", ErrInvalidConfig, err)
	}
	if !sha256Hex.MatchString(c.AgentCLISHA256) {
		return fmt.Errorf("%w: AgentCLISHA256 must be 64 lowercase hex digits", ErrInvalidConfig)
	}
	if c.agentSource != "" && c.AgentCLI != retainedClaudePath(filepath.Dir(c.RunsRoot), c.AgentCLISHA256, c.agentBundled) {
		return fmt.Errorf("%w: retained agent CLI must match the configured pin", ErrInvalidConfig)
	}
	if c.agentBundled && c.agentSigned == nil {
		return fmt.Errorf("%w: a bundled agent CLI needs its vendor signature check", ErrInvalidConfig)
	}
	if c.CodexCLI != "" || c.CodexCLISHA256 != "" {
		if err := resolvedPath(c.CodexCLI); err != nil {
			return fmt.Errorf("%w: CodexCLI: %w", ErrInvalidConfig, err)
		}
		if !sha256Hex.MatchString(c.CodexCLISHA256) {
			return fmt.Errorf("%w: CodexCLISHA256 must be 64 lowercase hex digits", ErrInvalidConfig)
		}
	}
	if c.codexSource != "" && c.CodexCLI != retainedCodexPath(filepath.Dir(c.RunsRoot), c.CodexCLISHA256) {
		return fmt.Errorf("%w: retained Codex CLI must match the configured pin", ErrInvalidConfig)
	}
	if len(c.ProtectedRoots) == 0 {
		return fmt.Errorf("%w: at least one protected root is required", ErrInvalidConfig)
	}
	for i, root := range c.ProtectedRoots {
		if err := resolvedPath(root); err != nil {
			return fmt.Errorf("%w: ProtectedRoots[%d]: %w", ErrInvalidConfig, i, err)
		}
		if i > 0 && root <= c.ProtectedRoots[i-1] {
			return fmt.Errorf("%w: protected roots must be sorted and unique, %q after %q",
				ErrInvalidConfig, root, c.ProtectedRoots[i-1])
		}
		if within(root, c.RunsRoot) {
			return fmt.Errorf("%w: protected root %q is inside RunsRoot", ErrInvalidConfig, root)
		}
	}
	if !slices.ContainsFunc(c.ProtectedRoots, func(root string) bool {
		return c.RunsRoot != root && within(c.RunsRoot, root)
	}) {
		return fmt.Errorf("%w: RunsRoot %q must be inside a protected root", ErrInvalidConfig, c.RunsRoot)
	}
	for i, port := range c.ReservedPorts {
		if port < 1 || port > 65535 || (i > 0 && port <= c.ReservedPorts[i-1]) {
			return fmt.Errorf("%w: reserved ports must be sorted, unique, and in 1-65535, %d at %d",
				ErrInvalidConfig, port, i)
		}
	}
	if len(c.Path) == 0 {
		return fmt.Errorf("%w: Path is required", ErrInvalidConfig)
	}
	for i, dir := range c.Path {
		if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.Contains(dir, ":") {
			return fmt.Errorf("%w: Path[%d] %q must be a clean absolute directory", ErrInvalidConfig, i, dir)
		}
	}
	durations := []struct {
		name  string
		value time.Duration
	}{
		{"StallLimit", c.StallLimit}, {"EndGrace", c.EndGrace}, {"EndProofTimeout", c.EndProofTimeout},
	}
	for _, d := range durations {
		if d.value <= 0 {
			return fmt.Errorf("%w: %s must be positive", ErrInvalidConfig, d.name)
		}
	}
	return nil
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (c Config) clone() Config {
	c.ProtectedRoots = slices.Clone(c.ProtectedRoots)
	c.ReservedPorts = slices.Clone(c.ReservedPorts)
	c.Path = slices.Clone(c.Path)
	return c
}

func (c Config) resolvedAgentCLI() error {
	if strings.Contains(filepath.Dir(c.AgentCLI), ":") {
		return fmt.Errorf("invalid PATH directory for %q", c.AgentCLI)
	}
	if c.launcherPin {
		return c.checkLauncherPath()
	}
	return resolvedPath(c.AgentCLI)
}

func resolvedPath(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%q must be a clean absolute path", path)
	}
	existing, rest := path, ""
	for {
		_, err := os.Lstat(existing)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("resolve %q: %w", path, err)
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return fmt.Errorf("resolve %q: no existing ancestor", path)
		}
		rest = filepath.Join(filepath.Base(existing), rest)
		existing = parent
	}
	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return fmt.Errorf("resolve %q: %w", path, err)
	}
	if filepath.Join(resolved, rest) != path {
		return fmt.Errorf("%q resolves to %q; give the resolved path", path, filepath.Join(resolved, rest))
	}
	return nil
}

func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}
