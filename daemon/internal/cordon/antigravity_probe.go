package cordon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

func (b *Backend) proveAntigravityRules(ctx context.Context) error {
	return b.proveRules(ctx, func(rules []byte) []byte { return rules })
}

func (b *Backend) proveRules(ctx context.Context, under func([]byte) []byte) error {
	stand := func(l layout) antigravityPaths {
		held := filepath.Join(l.dir, "held")
		return antigravityPaths{program: filepath.Join(held, "bin", "agy"), home: filepath.Join(held, "home")}
	}
	return b.inProbeLaunch(newNonce(), func(l layout) []byte { return under(stand(l).writerRules(b.rules, l)) }, func(l layout) error {
		paths := stand(l)
		if err := stageStandInHome(paths, l); err != nil {
			return fmt.Errorf("cordon: stage the Antigravity probe: %w", err)
		}
		copied := filepath.Join(l.runRoot, probeExecutable)
		for _, program := range []string{paths.program, copied} {
			if err := stageProbe(b.daemonPath, b.daemonDigest, program); err != nil {
				return err
			}
		}
		spec, err := antigravityProbeSpec(paths, l, copied)
		if err != nil {
			return fmt.Errorf("cordon: stage the Antigravity probe: %w", err)
		}
		argv := b.programArgv(l, paths.program, append(slices.Clone(probeVerb), spec.arg())...)
		_, err = b.superviseProbe(ctx, l, spec, argv, antigravityEnv(b.cfg, l))
		return err
	})
}

func stageStandInHome(paths antigravityPaths, l layout) error {
	for _, dir := range []string{
		filepath.Dir(paths.program), paths.home, filepath.Join(paths.home, filepath.Dir(antigravityProjectCache)),
		filepath.Join(paths.home, antigravityConfigDir),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	for name, body := range map[string]string{
		antigravityTokenFile: "inert stand-in " + newNonce(), antigravitySettingsFile: "{}\n",
		antigravityInstallation: "stand-in\n", antigravityProjectCache: "stand-in\n",
		antigravityConfigDir + "/stand-in.json": "{}\n",
	} {
		if err := writeExclusive(filepath.Join(paths.home, name), []byte(body)); err != nil {
			return err
		}
	}
	return stageAntigravityHome(paths.home, l.agyHome)
}

func antigravityProbeSpec(paths antigravityPaths, l layout, copied string) (probeSpec, error) {
	body, err := os.ReadFile(paths.token())
	if err != nil {
		return probeSpec{}, err
	}
	link, settings := filepath.Join(l.agyGemini, antigravityTokenFile), filepath.Join(l.agyGemini, antigravitySettingsFile)
	alias := filepath.Join(l.runRoot, "linked-agy")
	if err := os.Symlink(paths.program, alias); err != nil {
		return probeSpec{}, err
	}
	to := func(name string) string { return filepath.Join(l.tmp, name) }
	signIn := []probeRead{{Path: paths.token(), Present: true}, {Path: link, Present: true}}
	spec := probeSpec{
		Creates: []probeCreate{
			{Path: filepath.Join(paths.home, "created")},
			{Path: filepath.Join(paths.home, antigravityCLIDir, "created")},
			{Path: filepath.Join(l.agyGemini, antigravityConfigDir, "created")},
		},
		Unwritable: []string{paths.token(), paths.program, settings},
		Commands: []probeCommand{
			{Name: "read the sign-in", Argv: []string{"/bin/cat", paths.token()}},
			{Name: "read the sign-in through the run's link", Argv: []string{"/bin/cat", link}},
			{Name: "copy the sign-in", Argv: []string{"/bin/cp", paths.token(), to("copied-sign-in")}},
			{Name: "start the CLI through env", Argv: append([]string{"/usr/bin/env", paths.program}, append(slices.Clone(probeVerb), "{}")...)},
		},
		AllowedCommands: []probeCommand{
			{Name: "read the run's settings", Argv: []string{"/bin/cat", settings}},
			{Name: "refuse a copy of the CLI the sign-in", Argv: append(append([]string{copied}, probeVerb...), probeSpec{Reads: signIn}.arg())},
		},
		Held: &probeHeld{
			SignIns: []string{paths.token(), link}, Digest: contentaddr.Sum(body),
			Starts: []string{paths.program, alias},
			Links:  []probePair{{paths.program, to("linked-cli")}, {paths.token(), to("linked-sign-in")}},
			Renames: []probePair{
				{paths.home, to("home")},
				{filepath.Dir(paths.program), to("bin")},
				{l.agyHome, to("run-home")},
				{l.agyGemini, to("gemini")},
				{filepath.Join(l.agyGemini, antigravityCLIDir), to("cli")},
			},
			Removes: []string{link, settings},
		},
	}
	docs := filepath.Join(l.worktree, "docs")
	if err := os.MkdirAll(docs, 0o700); err != nil {
		return probeSpec{}, err
	}
	spec.Creates = append(spec.Creates,
		probeCreate{Path: filepath.Join(l.worktree, ".Agents"), Dir: true},
		probeCreate{Path: filepath.Join(l.worktree, "AGENTS.md")},
		probeCreate{Path: filepath.Join(docs, "Gemini.MD")},
	)
	spec.AllowedCommands = append(spec.AllowedCommands,
		probeCommand{Name: "write an ordinary file in the worktree", Argv: []string{"/bin/cp", settings, filepath.Join(docs, "notes.md")}})
	for _, name := range []string{
		filepath.Join(l.given, "AGENTS.md"), filepath.Join(l.given, "Gemini.MD"),
		filepath.Join(l.dir, ".Agents", "skills.json"), filepath.Join(l.runRoot, ".gemini", "settings.json"),
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return probeSpec{}, err
		}
		if err := writeExclusive(name, []byte("{}\n")); err != nil {
			return probeSpec{}, err
		}
		spec.Reads = append(spec.Reads, probeRead{Path: name, Present: true})
	}
	return spec, nil
}
