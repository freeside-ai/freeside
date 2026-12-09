package verify

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/procbound"
)

type Result struct {
	HeadSHA             string        `json:"head_sha"`
	EvaluatedSHA        string        `json:"evaluated_sha,omitempty"`
	RecipeDigest        domain.Digest `json:"recipe_digest"`
	Outcome             Outcome       `json:"outcome"`
	Steps               []Step        `json:"steps"`
	Findings            []Finding     `json:"findings"`
	TranscriptTruncated bool          `json:"transcript_truncated"`
	Evidence            []Evidence    `json:"-"`
}

func Verify(ctx context.Context, checkoutDir string, opts Options) (Result, error) {
	opts = opts.withDefaults()
	if err := opts.validate(); err != nil {
		return Result{}, err
	}
	scratch, err := os.MkdirTemp(opts.ScratchParent, ScratchPrefix)
	if err != nil {
		return Result{}, fmt.Errorf("create verify scratch: %w", err)
	}
	defer func() { _ = RemoveScratch(scratch) }()
	g, err := newGitRunner(ctx, opts.GitPath, checkoutDir, scratch)
	if err != nil {
		return Result{}, err
	}
	defer g.close()
	if err := g.verifyHead(ctx, opts.HeadSHA); err != nil {
		return Result{}, err
	}
	if err := verifyBase(ctx, g, opts.BaseSHA); err != nil {
		return Result{}, err
	}
	if opts.EvaluatedSHA != "" {
		if err := verifyEvaluated(ctx, g, opts.EvaluatedSHA, opts.BaseSHA, opts.HeadSHA); err != nil {
			return Result{}, err
		}
	}
	treeSHA := opts.treeSHA()
	trusted, err := loadTrustedRecipeBytes(ctx, g, opts.RecipeSource, opts.BaseSHA, opts.RecipePath, opts.Policy.MaxRecipeBytes)
	if err != nil {
		return Result{}, err
	}
	recipe, err := ParseRecipe(trusted)
	if err != nil {
		return Result{}, err
	}
	skips := recipe.Skips(opts.Changes)
	wantsHistory := false
	for i, cmd := range recipe.Commands {
		if skips[i] != nil {
			continue
		}
		room, ok := opts.Rooms[cmd.Class]
		if !ok {
			return Result{}, fmt.Errorf("recipe names execution class %q with no room: %w", cmd.Class, ErrRoomUnavailable)
		}
		if !cmd.History {
			continue
		}
		wantsHistory = true
		if _, ok := room.(EnvRoom); !ok {
			return Result{}, fmt.Errorf("recipe command %q asks for history, which the %q room can't give: %w", cmd.Argv[0], cmd.Class, ErrRoomUnavailable)
		}
	}
	recipeDigest := RecipeDigest(trusted)
	commandPaths := recipe.CommandPaths()
	if err := g.rejectSymlinkEntrypoints(ctx, treeSHA, commandPaths); err != nil {
		return Result{}, err
	}
	findings := flagControlPaths(opts.Changes, opts.Policy.ExtraVerificationControlPatterns, commandPaths, opts.RecipePath)
	divergence, err := recipeDivergence(ctx, g, opts.RecipeSource, treeSHA, opts.RecipePath, trusted, opts.Policy.MaxRecipeBytes)
	if err != nil {
		return Result{}, err
	}
	findings = append(findings, divergence...)
	if findings == nil {
		findings = []Finding{}
	}
	var hist *history
	if wantsHistory {
		if hist, err = buildHistory(ctx, g, scratch, treeSHA, opts.BaseSHA, opts.HeadSHA); err != nil {
			return Result{}, err
		}
	}
	steps, transcript, outcome, err := runRecipe(ctx, g, opts, recipe, skips, hist, scratch)
	if err != nil {
		return Result{}, err
	}
	rep := Report{
		HeadSHA:             opts.HeadSHA,
		BaseSHA:             opts.BaseSHA,
		EvaluatedSHA:        opts.EvaluatedSHA,
		HistoryBaseSHA:      hist.base(),
		RecipePath:          opts.RecipePath,
		RecipeDigest:        recipeDigest,
		Outcome:             outcome,
		Steps:               steps,
		Findings:            findings,
		TranscriptTruncated: transcript.Truncated(),
	}
	evidence, err := buildEvidence(opts, recipeDigest, rep, transcript.Bytes())
	if err != nil {
		return Result{}, err
	}
	return Result{
		HeadSHA:             opts.HeadSHA,
		EvaluatedSHA:        opts.EvaluatedSHA,
		RecipeDigest:        recipeDigest,
		Outcome:             outcome,
		Steps:               steps,
		Findings:            findings,
		TranscriptTruncated: transcript.Truncated(),
		Evidence:            evidence,
	}, nil
}

func (g *gitRunner) rejectSymlinkEntrypoints(ctx context.Context, commitSHA string, commandPaths []string) error {
	checked := map[string]bool{}
	for _, p := range commandPaths {
		segs := strings.Split(p, "/")
		for i := range segs {
			prefix := strings.Join(segs[:i+1], "/")
			if checked[prefix] {
				continue
			}
			checked[prefix] = true
			symlink, err := g.isTreeSymlink(ctx, commitSHA, prefix)
			if err != nil {
				return err
			}
			if symlink {
				return fmt.Errorf("recipe command entrypoint %q traverses symlink %q; name the target file directly: %w", p, prefix, ErrSymlinkEntrypoint)
			}
		}
	}
	return nil
}

func (g *gitRunner) isTreeSymlink(ctx context.Context, commitSHA, path string) (bool, error) {
	out, err := g.run(ctx, nil, "ls-tree", "-z", "--full-tree", commitSHA, "--", path)
	if err != nil {
		return false, err
	}
	rec, _, _ := strings.Cut(string(out), "\x00")
	if rec == "" {
		return false, nil
	}
	meta, _, _ := strings.Cut(rec, "\t")
	fields := strings.Fields(meta)
	return len(fields) >= 1 && fields[0] == "120000", nil
}

func runRecipe(ctx context.Context, g *gitRunner, opts Options, recipe Recipe, skips []*NotApplicableProof, hist *history, scratch string) ([]Step, *procbound.TailBuffer, Outcome, error) {
	steps := make([]Step, 0, len(recipe.Commands))
	transcript := procbound.NewTailBuffer(opts.Policy.MaxTranscriptBytes)
	outcome := OutcomePassed
	for i, cmd := range recipe.Commands {
		if skips[i] != nil {
			steps = append(steps, Step{Argv: cmd.Argv, Room: cmd.Class, NotApplicable: skips[i]})
			writeTranscriptSkip(transcript, cmd.Argv)
			continue
		}
		if opts.Progress != nil {
			opts.Progress(StepProgress{Ordinal: i, StepCount: len(recipe.Commands), Argv: slices.Clone(cmd.Argv)})
		}
		workspace := filepath.Join(scratch, fmt.Sprintf("workspace-%d", i))
		if err := g.materialize(ctx, opts.treeSHA(), workspace); err != nil {
			return nil, nil, "", err
		}
		room := opts.Rooms[cmd.Class]
		run := func(ctx context.Context) (StepResult, error) { return room.Run(ctx, workspace, cmd.Argv) }
		if cmd.History {
			if err := hist.install(workspace); err != nil {
				return nil, nil, "", err
			}
			envRoom := room.(EnvRoom)
			run = func(ctx context.Context) (StepResult, error) {
				return envRoom.RunEnv(ctx, workspace, cmd.Argv, hist.env)
			}
		}
		var seeded *StepBuildCache
		cacheDir := buildCacheDir(scratch, i)
		if cacheRoom, ok := room.(BuildCacheRoom); ok {
			cache, err := seedBuildCache(ctx, opts, cacheDir)
			if err != nil {
				return nil, nil, "", err
			}
			if seeded = &cache; !cache.Cold {
				var env []string
				if cmd.History {
					env = hist.env
				}
				run = func(ctx context.Context) (StepResult, error) {
					return cacheRoom.RunWithBuildCache(ctx, workspace, cacheDir, cmd.Argv, env)
				}
			}
		}
		res, err := runStep(ctx, opts.Policy.CommandTimeout, run)
		if err != nil {
			return nil, nil, "", fmt.Errorf("recipe command %q: %w", cmd.Argv[0], err)
		}
		step := Step{
			Argv: cmd.Argv, Room: cmd.Class, History: cmd.History, BuildCache: seeded,
			ExitCode: res.ExitCode, OutputTruncated: res.Truncated,
		}
		if placed, ok := room.(PlacedRoom); ok {
			placement := placed.Placement()
			if !placement.valid() {
				return nil, nil, "", fmt.Errorf("recipe command %q ran in a room with placement %+v: %w",
					cmd.Argv[0], placement, ErrInvalidOptions)
			}
			step.IsolationClass, step.ExecutionHostID = placement.IsolationClass, placement.ExecutionHostID
		}
		steps = append(steps, step)
		writeTranscriptStep(transcript, cmd.Argv, res)
		_ = RemoveScratch(workspace)
		_ = RemoveScratch(cacheDir)
		if res.ExitCode != 0 {
			outcome = OutcomeFailed
			break
		}
	}
	return steps, transcript, outcome, nil
}

func runStep(ctx context.Context, timeout time.Duration, run func(context.Context) (StepResult, error)) (StepResult, error) {
	stepCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		stepCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return run(stepCtx)
}

func writeTranscriptStep(w io.Writer, argv []string, res StepResult) {
	_, _ = w.Write([]byte("$ " + renderArgv(argv) + "\n"))
	_, _ = w.Write(res.Output)
	suffix := ""
	if res.Truncated {
		suffix = " (output truncated)"
	}
	_, _ = fmt.Fprintf(w, "exit %d%s\n\n", res.ExitCode, suffix)
}

func writeTranscriptSkip(w io.Writer, argv []string) {
	_, _ = w.Write([]byte("$ " + renderArgv(argv) + "\n"))
	_, _ = w.Write([]byte("not run: no changed path can affect it\n\n"))
}

func renderArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, tok := range argv {
		if needsQuoting(tok) {
			parts[i] = strconv.Quote(tok)
		} else {
			parts[i] = tok
		}
	}
	return strings.Join(parts, " ")
}

func needsQuoting(tok string) bool {
	if tok == "" {
		return true
	}
	for _, r := range tok {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			continue
		case strings.ContainsRune("@%+=:,./_-", r):
			continue
		default:
			return true
		}
	}
	return false
}
