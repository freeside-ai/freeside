package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

var (
	errCheckSubmissionUsage  = errors.New("usage")
	errCheckSubmissionFailed = errors.New("the submit inputs fail the check")
)

func runCheckSubmissionMain(args []string) {
	if err := runCheckSubmissionCommand(context.Background(), args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided check-submission:", err)
		if errors.Is(err, errCheckSubmissionUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func runCheckSubmissionCommand(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided check-submission", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg prelaunchConfig
	flags.StringVar(&cfg.Root, "root", "", "the root whose <root>/daemon/settings.json the run uses (required)")
	flags.StringVar(&cfg.TaskPath, "task", "", "the task file the run will submit (required)")
	flags.StringVar(&cfg.PolicyPath, "policy", "", "the resolved policy file the run will submit (required)")
	flags.StringVar(&cfg.PublicationPath, "publication", "", "the publication file the run will submit (required)")
	flags.StringVar(&cfg.WorkUnitPath, "work-unit", "", "the work-unit declaration the run will submit")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errCheckSubmissionUsage, err)
	}
	switch {
	case flags.NArg() != 0:
		return fmt.Errorf("%w: unexpected arguments: %v", errCheckSubmissionUsage, flags.Args())
	case cfg.Root == "" || !filepath.IsAbs(cfg.Root):
		return fmt.Errorf("%w: -root must name an absolute directory", errCheckSubmissionUsage)
	case cfg.TaskPath == "" || cfg.PolicyPath == "" || cfg.PublicationPath == "":
		return fmt.Errorf("%w: -task, -policy, and -publication are required", errCheckSubmissionUsage)
	}
	stateRoot, err := filepath.EvalSymlinks(filepath.Join(cfg.Root, "daemon"))
	if err != nil {
		return fmt.Errorf("%w: resolve state root: %w", errCheckSubmissionUsage, err)
	}
	paths := newDeputyPaths(stateRoot)
	settings, err := loadDeputySettings(paths.Settings)
	if err != nil {
		return err
	}
	record := prelaunchRecord{}
	checkPrelaunchInputs(ctx, &record, cfg, settings)
	failed := false
	for _, check := range record.Checks {
		if check.Status == compositionFailed {
			failed = true
			_, _ = fmt.Fprintf(stderr, "%s %s: %s; fix: %s\n", check.Group, check.Name, check.Evidence, check.Fix)
			continue
		}
		if _, err := fmt.Fprintf(stdout, "%s %s: %s\n", check.Group, check.Name, check.Evidence); err != nil {
			return err
		}
	}
	if failed {
		return errCheckSubmissionFailed
	}
	return nil
}
