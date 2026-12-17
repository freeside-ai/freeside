package cordon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

func vendorInstall(t *testing.T, name, body string) (source PinSource, link, state string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "install")
	build := filepath.Join(root, "2.1.3", name)
	for _, dir := range []string{filepath.Dir(build), filepath.Join(home, "bin"), filepath.Join(home, "state")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	execfixture.Write(t, build, []byte(body), 0o700)
	link = filepath.Join(home, "bin", name)
	if err := os.Symlink(build, link); err != nil {
		t.Fatal(err)
	}
	signed := func(path string) error {
		text, err := os.ReadFile(path) //nolint:gosec // G304: the test's own build
		if err != nil || !strings.Contains(string(text), "signed") {
			return errors.New("wrong team")
		}
		return nil
	}
	return PinSource{Name: "the CLI", Link: link, Root: root, Signed: signed, WatchTop: home}, link, filepath.Join(home, "state")
}

func TestRetainedBuildReportsItsVersionFromTheKeptCopy(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		vendor domain.AgentVendor
		output string
		want   string
		err    error
	}{
		"claude release":       {domain.AgentVendorClaude, "2.1.351 (Claude Code)", "2.1.351", nil},
		"codex release":        {domain.AgentVendorCodex, "codex-cli 0.177.4", "0.177.4", nil},
		"claude prerelease":    {domain.AgentVendorClaude, "2.1.351-beta.2 (Claude Code)", "", ErrPrerelease},
		"codex prerelease":     {domain.AgentVendorCodex, "codex-cli 0.178.0-alpha.1", "", ErrPrerelease},
		"another vendor's CLI": {domain.AgentVendorClaude, "codex-cli 0.177.4", "", ErrVersionUnreadable},
		"an extra line":        {domain.AgentVendorCodex, "codex-cli 0.177.4\nupdate available", "", ErrVersionUnreadable},
		"two parts":            {domain.AgentVendorCodex, "codex-cli 0.177", "", ErrVersionUnreadable},
		"too much":             {domain.AgentVendorCodex, "codex-cli " + strings.Repeat("1", 400), "", ErrVersionUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source, _, state := vendorInstall(t, string(tc.vendor), "#!/bin/sh\n# signed\ncat <<'END'\n"+tc.output+"\nEND\n")
			installed, err := FindInstalledBuild(tc.vendor, source)
			if err != nil {
				t.Fatal(err)
			}
			kept, err := installed.Retain(state)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(kept.Path, filepath.Join(state, retainedToolsDir, installed.Pin.SHA256)) {
				t.Errorf("kept at %s, want under its digest", kept.Path)
			}
			kept.confine = func(RetainedCLI, string) []string { return []string{"/usr/bin/env"} }
			version, err := kept.Version(t.Context())
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Errorf("Version = %v, %v; want %v", version, err, tc.err)
				}
				return
			}
			if err != nil || version.String() != tc.want {
				t.Errorf("Version = %v, %v; want %s", version, err, tc.want)
			}
		})
	}
}

func TestInstalledBuildRefusesAnotherSignerAndASwap(t *testing.T) {
	t.Parallel()
	ran := filepath.Join(t.TempDir(), "ran")
	source, link, state := vendorInstall(t, "codex", "#!/bin/sh\ntouch '"+ran+"'\n")
	refused, err := FindInstalledBuild(domain.AgentVendorCodex, source)
	if !errors.Is(err, ErrSignatureRefused) || filepath.Base(refused.Pin.Path) != "codex" || refused.Pin.SHA256 != "" {
		t.Errorf("an unsigned build = %+v, %v; want its path, no digest, and ErrSignatureRefused", refused.Pin, err)
	}
	build := filepath.Join(source.Root, "2.1.3", "codex")
	execfixture.Write(t, build, []byte("#!/bin/sh\n# signed\n"), 0o700)
	installed, err := FindInstalledBuild(domain.AgentVendorCodex, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(source.Root), ".claude.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installed.Recheck(); err != nil {
		t.Errorf("a file saved in the home folder changed the installed build: %v", err)
	}
	unchecked := source
	unchecked.Signed = func(string) error { return errSignatureUnchecked }
	if _, err := FindInstalledBuild(domain.AgentVendorCodex, unchecked); err == nil || errors.Is(err, ErrSignatureRefused) {
		t.Errorf("an unfinished signature check = %v, want an error that isn't a refusal", err)
	}
	next := filepath.Join(source.Root, "2.1.4")
	execfixture.Write(t, next, []byte("#!/bin/sh\n# signed later\n"), 0o700)
	if err := errors.Join(os.Remove(link), os.Symlink(next, link)); err != nil {
		t.Fatal(err)
	}
	if _, err := installed.Retain(state); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("Retain after the link moved = %v, want a refusal", err)
	}
	kept, err := RetainedBuild(state, domain.AgentVendorCodex, installed.Pin, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(kept.Path, 0o700), os.WriteFile(kept.Path, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o700)); err != nil { //nolint:gosec // G302,G306: the test replaces its own executable
		t.Fatal(err)
	}
	if _, err := kept.Version(t.Context()); err == nil {
		t.Error("a replaced copy reported a version")
	}
	if _, err := os.Lstat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unauthenticated build ran: %v", err)
	}
}
