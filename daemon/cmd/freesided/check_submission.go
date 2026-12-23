package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/admissionauth"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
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

type compositionIdentity struct {
	SubmissionID               string                        `json:"submission_id,omitempty"`
	SourceDigest               domain.Digest                 `json:"source_digest,omitempty"`
	PolicyDigest               domain.Digest                 `json:"policy_digest,omitempty"`
	PublicationDigest          domain.Digest                 `json:"publication_digest,omitempty"`
	WorkUnitDigest             domain.Digest                 `json:"work_unit_digest,omitempty"`
	ImplementationRunID        domain.RunID                  `json:"implementation_run_id,omitempty"`
	ImplementationInvocationID domain.InvocationID           `json:"implementation_invocation_id,omitempty"`
	CommitAuthor               engine.ProductionCommitAuthor `json:"-"`
}

func inspectCompositionIdentity(ctx context.Context, cfg preflightConfig) (compositionIdentity, error) {
	if cfg.SubmissionID == "" {
		return compositionIdentity{}, errors.New("-submission-id is required outside -launch")
	}
	spec, err := readSubmissionFile(cfg.TaskPath)
	if err != nil {
		return compositionIdentity{}, err
	}
	policyFile, err := readSubmissionFile(cfg.PolicyPath)
	if err != nil {
		return compositionIdentity{}, err
	}
	if err := strictjson.RejectDuplicateJSONKeys(policyFile.body); err != nil {
		return compositionIdentity{}, err
	}
	var keys []domain.PolicyKey
	if err := strictjson.Decode(
		policyFile.body, &keys, strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return compositionIdentity{}, err
	}
	policyDigest, err := (domain.ResolvedPolicy{Keys: keys}).ComputeDigest()
	if err != nil {
		return compositionIdentity{}, err
	}
	publicationFile, err := readSubmissionFile(cfg.PublicationPath)
	if err != nil {
		return compositionIdentity{}, err
	}
	if err := strictjson.RejectDuplicateJSONKeys(publicationFile.body); err != nil {
		return compositionIdentity{}, err
	}
	var publication engine.ProductionPublication
	if err := strictjson.Decode(
		publicationFile.body, &publication,
		strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
	); err != nil {
		return compositionIdentity{}, err
	}
	if err := publication.Validate(); err != nil {
		return compositionIdentity{}, err
	}
	if _, err := submittedSourceReference(spec.body, publication); err != nil &&
		!retainedSubmissionHolds(cfg.DBPath, cfg.SubmissionID, spec.body, publicationFile.body) {
		return compositionIdentity{}, err
	}
	publicationBody, err := json.Marshal(publication)
	if err != nil {
		return compositionIdentity{}, err
	}
	publicationDigest := submissionBytes(publicationBody).digest
	var (
		workUnit       *domain.WorkUnitDeclarationInput
		workUnitDigest domain.Digest
	)
	if cfg.WorkUnitPath != "" {
		workUnitFile, err := readSubmissionFile(cfg.WorkUnitPath)
		if err != nil {
			return compositionIdentity{}, err
		}
		if err := strictjson.RejectDuplicateJSONKeys(workUnitFile.body); err != nil {
			return compositionIdentity{}, err
		}
		var declared submittedWorkUnit
		if err := strictjson.Decode(
			workUnitFile.body, &declared,
			strictjson.TolerateInvalidUTF8, strictjson.Limit(maxSubmissionFileBytes),
		); err != nil {
			return compositionIdentity{}, err
		}
		slices.Sort(declared.DependsOnIssues)
		declared.DependsOnIssues = slices.Compact(declared.DependsOnIssues)
		workUnit = &domain.WorkUnitDeclarationInput{
			CompletionCriterion: declared.CompletionCriterion,
			BoundIssue:          declared.BoundIssue,
			DependsOnIssues:     declared.DependsOnIssues,
			DeclaredPaths:       engine.DeclaredPathScope(keys),
			ContractSerialized:  declared.ContractSerialized,
		}
		canonicalBody, err := json.Marshal(declared)
		if err != nil {
			return compositionIdentity{}, err
		}
		workUnitDigest = submissionBytes(canonicalBody).digest
	} else if !retainedUndeclaredSubmissionHolds(cfg.DBPath, cfg.SubmissionID, spec.body, publicationFile.body) {
		return compositionIdentity{}, errWorkUnitRequired
	}
	if !validSubmissionID(cfg.SubmissionID) {
		return compositionIdentity{}, errors.New("invalid submission identity")
	}
	runID := engine.ManualSubmissionRunID("cli:"+cfg.SubmissionID,
		cfg.ProjectID, spec.digest, policyDigest, publicationDigest, workUnitDigest)
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		return compositionIdentity{}, err
	}
	resolvedPolicy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		return compositionIdentity{}, err
	}
	if err := engine.SubmittedPathBoundary(resolvedPolicy); err != nil {
		return compositionIdentity{}, err
	}
	if err := engine.SubmittedEgressPolicy(resolvedPolicy); err != nil {
		if !retainedPreflightPolicyMatches(ctx, cfg, resolvedPolicy) {
			return compositionIdentity{}, err
		}
	}
	if _, err := admissionauth.ResolvedPathAllowlist(resolvedPolicy, resolvedPolicy.Digest, cfg.AllowedPaths); err != nil {
		return compositionIdentity{}, err
	}
	if workUnit != nil {
		if _, err := domain.NewWorkUnitDeclaration(
			*workUnit, runID, cfg.ProjectID, time.Unix(0, 0).UTC(),
		); err != nil {
			return compositionIdentity{}, err
		}
	}
	return compositionIdentity{
		SourceDigest: spec.digest, PolicyDigest: policyDigest,
		SubmissionID:      cfg.SubmissionID,
		PublicationDigest: publicationDigest, WorkUnitDigest: workUnitDigest,
		ImplementationRunID:        runID,
		ImplementationInvocationID: domain.InvocationID("inv-implement-" + string(runID)),
		CommitAuthor:               publication.CommitAuthor,
	}, nil
}

func retainedPreflightPolicyMatches(ctx context.Context, cfg preflightConfig, policy domain.ResolvedPolicy) bool {
	if cfg.DBPath == "" {
		return false
	}
	lock, err := daemonlock.Acquire(cfg.DBPath)
	if err != nil {
		return false
	}
	defer lock.Close() //nolint:errcheck // a failed lookup never exempts validation
	st, err := store.OpenReadOnly(ctx, cfg.DBPath, store.Options{ApprovedRecipes: cfg.storeRecipes()})
	if err != nil {
		return false
	}
	defer st.Close() //nolint:errcheck // a failed lookup never exempts validation
	matched := false
	if st.Read(ctx, func(tx *store.ReadTx) error {
		stored, err := tx.GetResolvedPolicy(ctx, policy.RunID)
		if err != nil {
			return err
		}
		matched = reflect.DeepEqual(stored, policy)
		return nil
	}) != nil {
		return false
	}
	return matched
}

func checkPrelaunchInputs(
	ctx context.Context, record *prelaunchRecord, cfg prelaunchConfig, settings loadedDeputySettings,
) *prelaunchInputs {
	fix := "correct the task, policy, publication, or work-unit file before submission"
	if _, err := domain.CanonicalTaskLineChoices(cfg.TaskLines); err != nil {
		record.fail(prelaunchGroupInputs, "submission", "--task-line: "+err.Error(), "name each role once, as role=enrollment/model/effort")
		return nil
	}
	identity, err := inspectCompositionIdentity(ctx, preflightConfig{
		SubmissionID: prelaunchSubmissionID,
		TaskPath:     cfg.TaskPath, PolicyPath: cfg.PolicyPath,
		PublicationPath: cfg.PublicationPath, WorkUnitPath: cfg.WorkUnitPath,
		ProjectID: settings.Repository.Project, AllowedPaths: settings.Repository.AllowedPaths,
	})
	var policy domain.ResolvedPolicy
	if err == nil {
		policy, err = checkSubmittedPolicy(cfg.PolicyPath, identity.ImplementationRunID)
	}
	var source domain.Artifact
	var sourceIssue string
	if err == nil {
		source, sourceIssue, err = prelaunchSourceArtifact(cfg.TaskPath, identity.SourceDigest)
	}
	if err != nil {
		record.fail(prelaunchGroupInputs, "submission", err.Error(), fix)
		return nil
	}
	record.pass(prelaunchGroupInputs, "submission", "the inputs pass submit's checks for a new submission to project "+
		string(settings.Repository.Project))
	return &prelaunchInputs{identity: identity, policy: policy, source: source.ID, sourceIssue: sourceIssue}
}

func prelaunchSourceArtifact(taskPath string, digest domain.Digest) (domain.Artifact, string, error) {
	task, err := readSubmissionFile(taskPath)
	if err != nil {
		return domain.Artifact{}, "", err
	}
	if task.digest != digest {
		return domain.Artifact{}, "", errors.New("the task file changed while it was checked")
	}
	artifact, err := engine.SubmissionArtifact(
		domain.ArtifactKindSpecification, task.digest, domain.EvidenceMediaTextMarkdown, int64(len(task.body)))
	return artifact, engine.TaskSourceIssue(task.body), err
}

func checkSubmittedPolicy(policyPath string, runID domain.RunID) (domain.ResolvedPolicy, error) {
	policyFile, err := readSubmissionFile(policyPath)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	var keys []domain.PolicyKey
	if err := json.Unmarshal(policyFile.body, &keys); err != nil {
		return domain.ResolvedPolicy{}, err
	}
	specificationRunID, err := engine.SpecificationRunIDForImplementation(runID)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	policy, err := domain.NewResolvedPolicy(specificationRunID, keys)
	if err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if _, err := runnerio.ResolveLaunchSizes(policy.Keys, runnerio.LaunchBound{}); err != nil {
		return domain.ResolvedPolicy{}, err
	}
	if _, err := specify.ParsePolicy(policy); err != nil {
		return domain.ResolvedPolicy{}, fmt.Errorf("validate specification policy: %w", err)
	}
	return policy, nil
}
