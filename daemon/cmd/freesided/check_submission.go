package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var (
	errCheckSubmissionUsage  = errors.New("usage")
	errCheckSubmissionFailed = errors.New("the submit inputs fail the check")
)

const checkSubmissionID = "check-submission"

type checkSubmissionConfig struct {
	Root, TaskPath, PolicyPath, PublicationPath, WorkUnitPath string
}

func runCheckSubmissionMain(args []string) {
	if err := runCheckSubmissionCommand(args, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freesided check-submission:", err)
		if errors.Is(err, errCheckSubmissionUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func runCheckSubmissionCommand(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("freesided check-submission", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg checkSubmissionConfig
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
	if err := checkSubmissionInputs(cfg, settings); err != nil {
		_, _ = fmt.Fprintf(stderr,
			"inputs submission: %s; fix: correct the task, policy, publication, or work-unit file before submission\n", err)
		return errCheckSubmissionFailed
	}
	_, err = fmt.Fprintf(stdout, "inputs submission: the inputs pass submit's checks for a new submission to project %s\n",
		settings.Repository.Project)
	return err
}

func checkSubmissionInputs(cfg checkSubmissionConfig, settings loadedDeputySettings) error {
	spec, err := readSubmissionFile(cfg.TaskPath)
	if err != nil {
		return err
	}
	policyFile, err := readSubmissionFile(cfg.PolicyPath)
	if err != nil {
		return err
	}
	if err := strictjson.RejectDuplicateJSONKeys(policyFile.body); err != nil {
		return err
	}
	var keys []domain.PolicyKey
	if err := strictjson.Decode(
		policyFile.body, &keys, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return err
	}
	policyDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		return err
	}
	publicationFile, err := readSubmissionFile(cfg.PublicationPath)
	if err != nil {
		return err
	}
	if err := strictjson.RejectDuplicateJSONKeys(publicationFile.body); err != nil {
		return err
	}
	var publication engine.ProductionPublication
	if err := strictjson.Decode(
		publicationFile.body, &publication,
		strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return err
	}
	if err := publication.Validate(); err != nil {
		return err
	}
	if _, err := submittedSourceReference(spec.body, publication); err != nil {
		return err
	}
	publicationBody, err := json.Marshal(publication)
	if err != nil {
		return err
	}
	publicationDigest := submissionBytes(publicationBody).digest
	if cfg.WorkUnitPath == "" {
		return errWorkUnitRequired
	}
	workUnitFile, err := readSubmissionFile(cfg.WorkUnitPath)
	if err != nil {
		return err
	}
	if err := strictjson.RejectDuplicateJSONKeys(workUnitFile.body); err != nil {
		return err
	}
	var declared submittedWorkUnit
	if err := strictjson.Decode(
		workUnitFile.body, &declared,
		strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return err
	}
	slices.Sort(declared.DependsOnIssues)
	declared.DependsOnIssues = slices.Compact(declared.DependsOnIssues)
	workUnit := domain.WorkUnitDeclarationInput{
		CompletionCriterion: declared.CompletionCriterion,
		BoundIssue:          declared.BoundIssue,
		DependsOnIssues:     declared.DependsOnIssues,
		DeclaredPaths:       engine.DeclaredPathScope(keys),
		ContractSerialized:  declared.ContractSerialized,
	}
	canonicalBody, err := json.Marshal(declared)
	if err != nil {
		return err
	}
	workUnitDigest := submissionBytes(canonicalBody).digest
	runID := engine.ManualSubmissionRunID("cli:"+checkSubmissionID,
		settings.Repository.Project, spec.digest, policyDigest, publicationDigest, workUnitDigest)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		return err
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		return err
	}
	if err := engine.SubmittedPathBoundary(resolvedPolicy); err != nil {
		return err
	}
	if err := engine.SubmittedEgressPolicy(resolvedPolicy); err != nil {
		return err
	}
	if _, err := admissionauth.ResolvedPathAllowlist(resolvedPolicy, resolvedPolicy.Digest, settings.Repository.AllowedPaths); err != nil {
		return err
	}
	if _, err := domain.NewWorkUnitDeclaration(
		workUnit, runID, settings.Repository.Project, time.Unix(0, 0).UTC(),
	); err != nil {
		return err
	}
	if _, err := runnerio.ResolveLaunchSizes(resolvedPolicy.Keys, runnerio.LaunchBound{}); err != nil {
		return err
	}
	if _, err := specify.ParsePolicy(resolvedPolicy); err != nil {
		return fmt.Errorf("validate specification policy: %w", err)
	}
	_, err = engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, spec.digest, domain.EvidenceMediaTextMarkdown, int64(len(spec.body)))
	return err
}
