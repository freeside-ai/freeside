package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestCheckHostNamesTheFirstFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	base, _ := promptPackagesFixture(t)
	base.ContainerBin = filepath.Join(root, "container")
	base.ExporterImage = "registry.local/exporter@sha256:" + strings.Repeat("a", 64)
	base.ReviewImage = "registry.local/reviewer@sha256:" + strings.Repeat("b", 64)
	base.SeedRoot = filepath.Join(root, "seed")
	base.ReviewInstructions = filepath.Join(root, "review.md")
	base.ReviewAuthSnapshot = filepath.Join(root, "codex-auth")
	execfixture.Write(t, base.ContainerBin, []byte("#!/bin/sh\n"), 0o700)
	if err := os.WriteFile(base.ReviewInstructions, []byte("Review the change.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base.ReviewAuthSnapshot, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	passing := func() hostProbes {
		return hostProbes{
			imageInStore: func(context.Context, string, string) error { return nil },
			lookPath:     func(string) (string, error) { return "/usr/bin/git", nil },
			seedClean:    func(context.Context, string) error { return nil },
		}
	}
	if err := checkHost(t.Context(), base, passing()); err != nil {
		t.Fatalf("passing host = %v, want nil", err)
	}

	failed := errors.New("failed")
	native, absentReviewer := base, passing()
	native.ReviewAuthMode, native.ReviewInputRoot = runnerio.CodexAuthSubscription, root
	native.Cordon.CodexCLI, native.Cordon.CodexCLISHA256 = filepath.Join(root, "codex"), strings.Repeat("c", 64)
	absentReviewer.imageInStore = func(_ context.Context, _, ref string) error {
		if ref == native.ReviewImage {
			return failed
		}
		return nil
	}
	if err := checkHost(t.Context(), native, absentReviewer); err != nil {
		t.Fatalf("a cordoned Codex reviewer with no reviewer image = %v, want nil", err)
	}
	for _, tc := range []struct {
		want   string
		change func(*ClaudeDriverConfig, *hostProbes)
	}{
		{"host_tools.container", func(cfg *ClaudeDriverConfig, _ *hostProbes) {
			cfg.ContainerBin = filepath.Join(root, "absent", "container")
		}},
		{"host_tools.container", func(cfg *ClaudeDriverConfig, _ *hostProbes) { cfg.ContainerBin = root }},
		{"host_tools.git", func(_ *ClaudeDriverConfig, probes *hostProbes) {
			probes.lookPath = func(string) (string, error) { return "", failed }
		}},
		{"reviewer_image", func(cfg *ClaudeDriverConfig, probes *hostProbes) {
			probes.imageInStore = func(_ context.Context, _, ref string) error {
				if ref == cfg.ReviewImage {
					return failed
				}
				return nil
			}
		}},
		{"agent_base_image", func(cfg *ClaudeDriverConfig, probes *hostProbes) {
			*cfg = noImageClaudeConfig(*cfg)
			base := string(cfg.AgentBaseImage)
			probes.imageInStore = func(_ context.Context, _, ref string) error {
				if ref == base {
					return failed
				}
				return nil
			}
		}},
		{"seed_root", func(_ *ClaudeDriverConfig, probes *hostProbes) {
			probes.seedClean = func(context.Context, string) error { return failed }
		}},
		{"prompt_packages", func(cfg *ClaudeDriverConfig, _ *hostProbes) {
			cfg.RemediationPromptPackageFile = filepath.Join(root, "absent.md")
		}},
		{"review_instructions", func(cfg *ClaudeDriverConfig, _ *hostProbes) {
			cfg.ReviewInstructions = cfg.ReviewAuthSnapshot
		}},
	} {
		cfg, probes := base, passing()
		tc.change(&cfg, &probes)
		var named *HostCheckError
		if err := checkHost(t.Context(), cfg, probes); !errors.As(err, &named) || named.Check != tc.want ||
			named.Fix == "" {
			t.Errorf("%s: got %v, want a HostCheckError naming it and its fix", tc.want, err)
		}
	}
}

func TestOnlyAnAbsentContainerCLIIsRetried(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	present, plain, locked := filepath.Join(root, "container"), filepath.Join(root, "plain"), filepath.Join(root, "locked")
	execfixture.Write(t, present, []byte("#!/bin/sh\n"), 0o700)
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	if err := checkContainerCLI(present); err != nil {
		t.Fatalf("an executable CLI = %v", err)
	}
	stored := func(path string) error {
		return &StoredCompositionError{Err: fmt.Errorf("check the host: %w", checkContainerCLI(path))}
	}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"absent":                      {err: stored(filepath.Join(root, "absent")), want: filepath.Join(root, "absent")},
		"absent directory":            {err: stored(filepath.Join(root, "gone", "container")), want: filepath.Join(root, "gone", "container")},
		"a directory":                 {err: stored(root)},
		"not executable":              {err: stored(plain)},
		"unreadable directory":        {err: stored(filepath.Join(locked, "container"))},
		"absent and another fault":    {err: errors.Join(stored(filepath.Join(root, "absent")), errors.New("other"))},
		"another start check":         {err: &StoredCompositionError{Err: &HostCheckError{Check: "seed_root", Err: os.ErrNotExist}}},
		"absent behind a single join": {err: errors.Join(stored(filepath.Join(root, "absent"))), want: filepath.Join(root, "absent")},
	} {
		if name == "unreadable directory" && os.Geteuid() == 0 {
			continue
		}
		got := MissingContainerCLIOnly(tc.err)
		switch {
		case tc.want == "" && got != nil:
			t.Errorf("%s: retried for %s", name, got.Path)
		case tc.want != "" && (got == nil || got.Path != tc.want):
			t.Errorf("%s: missing CLI = %v, want %s", name, got, tc.want)
		}
	}
}
