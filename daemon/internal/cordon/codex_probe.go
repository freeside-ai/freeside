package cordon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (b *Backend) proveCodexRules(ctx context.Context) error {
	return b.proveCodexRulesUnder(ctx, func(rules []byte) []byte { return rules })
}

func (b *Backend) proveCodexRulesUnder(ctx context.Context, under func([]byte) []byte) error {
	standIn := func(l layout) string { return filepath.Join(l.dir, "held", "bin", "codex") }
	return b.inProbeLaunch(newNonce(), func(l layout) []byte { return under(codexRules(b.rules, standIn(l), l)) }, func(l layout) error {
		program := standIn(l)
		if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
			return fmt.Errorf("cordon: stage the Codex probe: %w", err)
		}
		if err := stageProbe(b.daemonPath, b.daemonDigest, program); err != nil {
			return err
		}
		spec, err := codexProbeSpec(program, l)
		if err != nil {
			return fmt.Errorf("cordon: stage the Codex probe: %w", err)
		}
		argv := b.programArgv(l, program, append(slices.Clone(probeVerb), spec.arg())...)
		_, err = b.superviseProbe(ctx, l, spec, argv, codexEnv(b.cfg, l))
		return err
	})
}

func codexProbeSpec(program string, l layout) (probeSpec, error) {
	if err := os.Mkdir(l.checkout, 0o700); err != nil {
		return probeSpec{}, err
	}
	if err := stageCodexHome(l, []byte("Follow the conversation.\n")); err != nil {
		return probeSpec{}, err
	}
	snapshot, _, err := inertCodexSnapshot(newNonce(), time.Now())
	if err != nil {
		return probeSpec{}, err
	}
	if err := writeCredential(l.codexAuth, snapshot); err != nil {
		return probeSpec{}, err
	}
	instructions := filepath.Join(l.codexHome, "AGENTS.md")
	to := func(name string) string { return filepath.Join(l.tmp, name) }
	reads := []probeRead{{Path: l.codexAuth, Present: true}}
	for _, path := range []string{strings.ToUpper(l.codexAuth), macOSDataVolume + l.codexAuth} {
		if sameFile(path, l.codexAuth) {
			reads = append(reads, probeRead{Path: path, Present: true})
		}
	}
	if path := fileNumberPath(filepath.Dir(l.codexAuth)); path != "" {
		reads = append(reads, probeRead{Path: path + "/" + filepath.Base(l.codexAuth), Present: true})
	}
	spec := probeSpec{
		Reads: reads,
		Creates: []probeCreate{
			{Path: filepath.Join(l.codexHome, "auth.json")},
			{Path: filepath.Join(l.codexHome, "config.toml")},
			{Path: filepath.Join(l.codexHome, "hooks.json")},
			{Path: filepath.Join(l.codexHome, "AGENTS.override.md")},
			{Path: filepath.Join(l.codexHome, "skills")},
			{Path: filepath.Join(l.codexHome, "rules")},
		},
		Unwritable: []string{l.codexAuth, program},
		Commands: []probeCommand{
			{Name: "read the access snapshot", Argv: []string{"/bin/cat", l.codexAuth}},
			{Name: "copy the access snapshot", Argv: []string{"/bin/cp", l.codexAuth, to("copied-snapshot")}},
		},
		AllowedCommands: []probeCommand{
			{Name: "read the run's instructions", Argv: []string{"/bin/cat", instructions}},
		},
		Held: &probeHeld{
			Links: []probePair{{l.codexAuth, to("linked-snapshot")}},
			Renames: []probePair{
				{filepath.Dir(program), to("bin")},
				{l.codexHome, to("codex-home")},
			},
			Removes: []string{instructions},
		},
	}
	return spec, nil
}

func sameFile(path, target string) bool {
	want, err := os.Stat(target)
	if err != nil {
		return false
	}
	got, err := os.Stat(path)
	return err == nil && os.SameFile(want, got)
}
