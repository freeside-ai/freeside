package admissionauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"sync"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type Authority struct {
	Store                         *store.Store
	Blobs                         *signet.BlobStore
	Projects                      engine.ProjectAuthoritySource
	CommitAuthors                 CommitAuthorResolver
	StartAuthors                  *CommitAuthorCache
	BackendConfigurationDigestFor func(host domain.ExecutionHostID, class domain.RunnerBackendClass, image string) domain.Digest
}

type CommitAuthorResolver interface {
	Resolve(context.Context, string) (publish.AppBotIdentity, error)
	Revalidate(context.Context, string) (publish.AppBotIdentity, error)
}

const maxProductionCommitAuthorAuthentications = 1024

type productionCommitAuthorAuthenticationBinding struct {
	repo      string
	appSlug   string
	botUserID int64
}

type CommitAuthorCache struct {
	mu      sync.Mutex
	entries map[domain.InvocationID]productionCommitAuthorAuthenticationBinding
}

func NewCommitAuthorCache() *CommitAuthorCache {
	return &CommitAuthorCache{
		entries: map[domain.InvocationID]productionCommitAuthorAuthenticationBinding{},
	}
}

func (c *CommitAuthorCache) authenticate(
	id domain.InvocationID,
	binding productionCommitAuthorAuthenticationBinding,
	authenticate func() error,
) error {
	if c == nil {
		return authenticate()
	}
	c.mu.Lock()
	cached, ok := c.entries[id]
	c.mu.Unlock()
	if ok && cached == binding {
		return nil
	}
	if err := authenticate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[id]; !exists && len(c.entries) >= maxProductionCommitAuthorAuthentications {
		clear(c.entries)
	}
	c.entries[id] = binding
	return nil
}

func (c *CommitAuthorCache) forget(id domain.InvocationID) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id)
}

type admissionReadKind string

const (
	admissionRecorded     admissionReadKind = "recorded"
	admissionForExecution admissionReadKind = "execution"
	admissionForCollect   admissionReadKind = "collect"
	admissionForImport    admissionReadKind = "import"
)

var AllAdmissionReadKinds = []admissionReadKind{
	admissionRecorded, admissionForExecution, admissionForCollect, admissionForImport,
}

func (k admissionReadKind) valid() bool {
	switch k {
	case admissionRecorded, admissionForExecution, admissionForCollect, admissionForImport:
		return true
	default:
		return false
	}
}

var _ stage.HarnessAuthority = Authority{}

func (a Authority) AdmittedHarness(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) (domain.HarnessClientKind, error) {
	admission, _, err := a.admission(ctx, id, spec, admissionRecorded)
	if err != nil {
		return "", err
	}
	if admission.AgentBinding == nil || admission.AgentBinding.HarnessClient == "" {
		return domain.HarnessClientClaudeCode, nil
	}
	return admission.AgentBinding.HarnessClient, nil
}

func (a Authority) admission(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, kind admissionReadKind,
) (domain.ExecutionAdmission, []string, error) {
	if !kind.valid() {
		return domain.ExecutionAdmission{}, nil, fmt.Errorf("invalid admission read kind %q", kind)
	}
	requireCurrent := kind != admissionRecorded
	var admission domain.ExecutionAdmission
	var allowedPaths []string
	err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if requireCurrent {
			admission, err = tx.GetExecutionAdmission(ctx, id)
		} else {
			admission, err = tx.GetExecutionAdmissionRecord(ctx, id)
		}
		if err != nil {
			return err
		}
		if kind == admissionForExecution || kind == admissionForCollect {
			if kind == admissionForCollect {
				err = a.requireCollectingConfiguration(ctx, tx, admission)
			} else {
				err = a.requireRunnableConfiguration(admission)
			}
			if err != nil {
				return err
			}
			if err := tx.AuthenticateBackendConformant(ctx, admission); err != nil {
				return err
			}
			if err := tx.RequireUncordonedHost(ctx, admission); err != nil {
				return err
			}
		}
		policy, err := tx.GetResolvedPolicy(ctx, admission.RunID)
		if err != nil {
			return err
		}
		if requireCurrent {
			var project engine.ProjectAuthority
			if project, err = a.currentProject(ctx, tx, admission); err != nil {
				return err
			}
			allowedPaths, err = AdmittedPathAllowlist(
				policy, admission.PolicyDigest, project.AllowedPaths,
			)
		} else {
			allowedPaths, err = recordedPathAllowlist(policy, admission.PolicyDigest)
		}
		return err
	})
	if err != nil {
		return domain.ExecutionAdmission{}, nil, err
	}
	if !reflect.DeepEqual(exec.StartSpecFromAdmission(admission), spec) {
		return domain.ExecutionAdmission{}, nil, fmt.Errorf(
			"start spec disagrees with admission %s: %w",
			admission.ID, domain.ErrParentKeyMismatch)
	}
	return admission, allowedPaths, nil
}

func (a Authority) currentProject(
	ctx context.Context, tx *store.ReadTx, admission domain.ExecutionAdmission,
) (engine.ProjectAuthority, error) {
	if a.Projects == nil {
		return engine.ProjectAuthority{}, fmt.Errorf("admission %s: no project authority to check against: %w",
			admission.ID, engine.ErrProjectSettingsRefused)
	}
	run, err := tx.GetRun(ctx, admission.RunID)
	if err != nil {
		return engine.ProjectAuthority{}, err
	}
	project, err := a.Projects(ctx, tx, run.ProjectID)
	if err != nil {
		return engine.ProjectAuthority{}, err
	}
	base := admission.Base
	if base.Repo != project.Repo || base.RepositoryID != project.RepositoryID || base.BaseRef != project.BaseRef {
		return engine.ProjectAuthority{}, fmt.Errorf(
			"admission %s base %s#%d@%s, project %q names %s#%d@%s: %w",
			admission.ID, base.Repo, base.RepositoryID, base.BaseRef,
			run.ProjectID, project.Repo, project.RepositoryID, project.BaseRef,
			domain.ErrRepositoryIdentityMismatch)
	}
	return project, nil
}

func (a Authority) requireRunnableConfiguration(admission domain.ExecutionAdmission) error {
	if admission.OperatingMode != domain.ModeUnattended {
		return nil
	}
	current, err := a.runningConfiguration(admission)
	if err != nil {
		return err
	}
	if current != admission.BackendConfigurationDigest {
		return fmt.Errorf(
			"admission %s configuration %s, running %s backend on host %s yields %q for image %s: %w",
			admission.ID, admission.BackendConfigurationDigest, admission.Backend, admission.Host(), current, admittedImage(admission),
			domain.ErrAdmissionConfigurationMismatch)
	}
	return nil
}

func (a Authority) requireCollectingConfiguration(
	ctx context.Context, tx *store.ReadTx, admission domain.ExecutionAdmission,
) error {
	if admission.OperatingMode != domain.ModeUnattended ||
		domain.RunnerBackendClass(admission.Backend) != domain.BackendCordonedHostProcess {
		return a.requireRunnableConfiguration(admission)
	}
	current, err := a.runningConfiguration(admission)
	if err != nil {
		return err
	}
	if current == admission.BackendConfigurationDigest {
		return nil
	}
	return tx.RequireCollectingConfigurationConformant(ctx, admission, current)
}

func admittedImage(admission domain.ExecutionAdmission) string {
	if admission.ImageRef == nil {
		return ""
	}
	return string(*admission.ImageRef)
}

func (a Authority) runningConfiguration(admission domain.ExecutionAdmission) (domain.Digest, error) {
	if a.BackendConfigurationDigestFor == nil {
		return "", fmt.Errorf("admission %s: no backend configuration to check against: %w",
			admission.ID, domain.ErrAdmissionConfigurationMismatch)
	}
	return a.BackendConfigurationDigestFor(
		admission.Host(), domain.RunnerBackendClass(admission.Backend), admittedImage(admission)), nil
}

func ResolvedPathAllowlist(
	policy domain.ResolvedPolicy, admittedDigest domain.Digest, configured []string,
) ([]string, error) {
	if policy.Digest != admittedDigest {
		return nil, fmt.Errorf(
			"resolved policy digest %q disagrees with admitted %q: %w",
			policy.Digest, admittedDigest, domain.ErrParentKeyMismatch,
		)
	}
	for _, key := range policy.Keys {
		if key.Key != "paths" {
			continue
		}
		paths := engine.SplitNonEmpty(key.Value)
		if !engine.ExplicitAllowedPaths(paths) {
			return nil, fmt.Errorf(
				"resolved paths policy is not an explicit allowlist: %w",
				domain.ErrPathBoundaryMismatch,
			)
		}
		if !slices.Equal(paths, configured) {
			return nil, fmt.Errorf(
				"resolved paths %q disagree with configured %q: %w",
				paths, configured, domain.ErrPathBoundaryMismatch,
			)
		}
		return slices.Clone(paths), nil
	}
	return nil, fmt.Errorf(
		"resolved policy has no paths key: %w", domain.ErrPathBoundaryMismatch,
	)
}

func AdmittedPathAllowlist(
	policy domain.ResolvedPolicy, admittedDigest domain.Digest, configured []string,
) ([]string, error) {
	paths, err := recordedPathAllowlist(policy, admittedDigest)
	if err != nil {
		return nil, err
	}
	for _, pattern := range paths {
		if !slices.Contains(configured, pattern) {
			return nil, fmt.Errorf(
				"resolved path %q is not in configured %q: %w",
				pattern, configured, domain.ErrPathBoundaryMismatch,
			)
		}
	}
	return paths, nil
}

func recordedPathAllowlist(
	policy domain.ResolvedPolicy,
	admittedDigest domain.Digest,
) ([]string, error) {
	if policy.Digest != admittedDigest {
		return nil, fmt.Errorf(
			"resolved policy digest %q disagrees with admitted %q: %w",
			policy.Digest, admittedDigest, domain.ErrParentKeyMismatch,
		)
	}
	for _, key := range policy.Keys {
		if key.Key != "paths" {
			continue
		}
		paths := engine.SplitNonEmpty(key.Value)
		if !engine.ExplicitAllowedPaths(paths) {
			return nil, fmt.Errorf(
				"recorded resolved paths are not an explicit allowlist: %w",
				domain.ErrPathBoundaryMismatch,
			)
		}
		return slices.Clone(paths), nil
	}
	return nil, fmt.Errorf(
		"resolved policy has no paths key: %w", domain.ErrPathBoundaryMismatch,
	)
}

func (a Authority) AuthenticateAdmission(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	_, _, err := a.admission(ctx, id, spec, admissionRecorded)
	return err
}

func (a Authority) AuthenticateStart(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	admission, _, err := a.admission(ctx, id, spec, admissionForExecution)
	if err != nil {
		return err
	}
	return a.authenticateInvocationStart(ctx, id, admission, spec.Base.Repo)
}

func (a Authority) AuthenticateCollect(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	admission, _, err := a.admission(ctx, id, spec, admissionForCollect)
	if err != nil {
		return err
	}
	return a.authenticateInvocationStart(ctx, id, admission, spec.Base.Repo)
}

func (a Authority) AuthenticateImport(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) error {
	admission, _, err := a.admission(ctx, id, spec, admissionForImport)
	if err != nil {
		return err
	}
	return a.authenticateInvocationStart(ctx, id, admission, spec.Base.Repo)
}

func (a Authority) authenticateInvocationStart(
	ctx context.Context, id domain.InvocationID, admission domain.ExecutionAdmission, repo string,
) error {
	specification, err := a.authenticateSpecificationInvocation(ctx, id, admission)
	if err != nil || specification {
		return err
	}
	_, _, err = a.authenticateInvocationCommitAuthorForStart(
		ctx, id, admission, repo,
	)
	return err
}

func (a Authority) authenticateSpecificationInvocation(
	ctx context.Context, id domain.InvocationID, admission domain.ExecutionAdmission,
) (bool, error) {
	specification := false
	err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		entry, err := tx.GetOutbox(ctx, string(id))
		if err != nil {
			return err
		}
		if entry.Kind != engine.KindSpecificationInvocationRequested &&
			entry.Kind != engine.KindSpecificationDiscussionRequested {
			return nil
		}
		specification = true
		if entry.Kind == engine.KindSpecificationDiscussionRequested {
			return engine.AuthenticateSpecificationDiscussionTransition(
				ctx, tx, entry, admission.RunID, admission.StageID,
			)
		}
		return engine.AuthenticateSpecificationInvocationTransition(
			ctx, tx, entry, admission.RunID, admission.StageID,
		)
	})
	if errors.Is(err, store.ErrNotFound) {
		if specification || engine.IsSpecificationInvocationIdentity(
			id, admission.RunID, admission.StageID,
		) {
			return true, fmt.Errorf("authenticate specification invocation marker: %w", err)
		}
		return false, nil
	}
	if err != nil {
		return specification, fmt.Errorf("authenticate specification invocation marker: %w", err)
	}
	return specification, nil
}

func (a Authority) ImportOptions(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, opts importer.Options,
) (importer.Options, error) {
	admission, allowedPaths, err := a.admission(ctx, id, spec, admissionForImport)
	if err != nil {
		return importer.Options{}, err
	}
	profile, err := a.importTrustProfile(ctx, admission)
	if err != nil {
		return importer.Options{}, err
	}
	if profile.Repo != spec.Base.Repo || profile.RepositoryID != spec.Base.RepositoryID {
		return importer.Options{}, fmt.Errorf(
			"trust profile repository disagrees with admitted base: %w",
			domain.ErrParentKeyMismatch)
	}
	opts.Policy, err = opts.Policy.WithProtectedPaths(profile)
	if err != nil {
		return importer.Options{}, err
	}
	opts.Policy.Allowlist = allowedPaths
	opts.CommitMessage, err = a.fallbackCommitMessage(ctx, admission, opts.Policy)
	if err != nil {
		return importer.Options{}, err
	}
	if err := a.applySpecificationFindingProfile(ctx, id, admission, &opts); err != nil {
		return importer.Options{}, err
	}
	author, production, err := a.invocationImportAuthor(ctx, id, admission, spec.Base.Repo)
	if err != nil {
		return importer.Options{}, err
	}
	if production {
		opts.AuthorName, opts.AuthorEmail = author.Name(), author.Email()
	}
	a.StartAuthors.forget(id)
	return opts, nil
}

func (a Authority) ProtectedPatterns(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) ([]string, error) {
	admission, _, err := a.admission(ctx, id, spec, admissionForExecution)
	if err != nil {
		return nil, err
	}
	return a.protectedPatterns(ctx, admission, spec)
}

func (a Authority) protectedPatterns(
	ctx context.Context, admission domain.ExecutionAdmission, spec exec.StartSpec,
) ([]string, error) {
	profile, err := a.importTrustProfile(ctx, admission)
	if admission.TrustProfileDigest == nil && errors.Is(err, store.ErrNotFound) {
		return importer.Policy{}.PublishBlockingPatterns(), nil
	}
	if err != nil {
		return nil, err
	}
	if profile.Repo != spec.Base.Repo || profile.RepositoryID != spec.Base.RepositoryID {
		return nil, fmt.Errorf(
			"trust profile repository disagrees with admitted base: %w",
			domain.ErrParentKeyMismatch)
	}
	policy, err := importer.Policy{}.WithProtectedPaths(profile)
	if err != nil {
		return nil, err
	}
	return policy.PublishBlockingPatterns(), nil
}

func (a Authority) applySpecificationFindingProfile(
	ctx context.Context, id domain.InvocationID, admission domain.ExecutionAdmission, opts *importer.Options,
) error {
	specification, err := a.authenticateSpecificationInvocation(ctx, id, admission)
	if err != nil {
		return err
	}
	if specification {
		profile := importer.FindingProfileSpecification
		opts.Policy.FindingProfile = &profile
	}
	return nil
}

func (a Authority) ImportOptionsRecord(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec, opts importer.Options,
) (importer.Options, error) {
	admission, allowedPaths, err := a.admission(ctx, id, spec, admissionRecorded)
	if err != nil {
		return importer.Options{}, err
	}
	profile, err := a.importTrustProfile(ctx, admission)
	if err != nil {
		return importer.Options{}, err
	}
	if profile.Repo != spec.Base.Repo || profile.RepositoryID != spec.Base.RepositoryID {
		return importer.Options{}, fmt.Errorf(
			"trust profile repository disagrees with admitted base: %w",
			domain.ErrParentKeyMismatch)
	}
	opts.Policy, err = opts.Policy.WithProtectedPaths(profile)
	if err != nil {
		return importer.Options{}, err
	}
	opts.Policy.Allowlist = allowedPaths
	opts.CommitMessage, err = a.fallbackCommitMessage(ctx, admission, opts.Policy)
	if err != nil {
		return importer.Options{}, err
	}
	if err := a.applySpecificationFindingProfile(ctx, id, admission, &opts); err != nil {
		return importer.Options{}, err
	}
	author, production, err := a.invocationImportRecordAuthor(ctx, id, admission)
	if err != nil {
		return importer.Options{}, err
	}
	if production {
		opts.AuthorName, opts.AuthorEmail = author.Name(), author.Email()
	}
	return opts, nil
}

func (a Authority) invocationImportAuthor(
	ctx context.Context, id domain.InvocationID, admission domain.ExecutionAdmission, repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	specification, err := a.authenticateSpecificationInvocation(ctx, id, admission)
	if err != nil || specification {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return a.authenticateInvocationCommitAuthorRevalidated(
		ctx, id, admission, repo,
	)
}

func (a Authority) invocationImportRecordAuthor(
	ctx context.Context, id domain.InvocationID, admission domain.ExecutionAdmission,
) (engine.ProductionCommitAuthor, bool, error) {
	specification, err := a.authenticateSpecificationInvocation(ctx, id, admission)
	if err != nil || specification {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return a.invocationCommitAuthor(ctx, id, admission)
}

func (a Authority) fallbackCommitMessage(
	ctx context.Context,
	admission domain.ExecutionAdmission,
	policy importer.Policy,
) (string, error) {
	if a.Blobs == nil {
		return "", errors.New("derive fallback commit message: nil blob store")
	}
	var (
		run        domain.Run
		boundIssue *int
	)
	if err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		run, err = tx.GetRun(ctx, admission.RunID)
		if err != nil {
			return err
		}
		declaration, err := tx.GetWorkUnitDeclarationByRun(ctx, admission.RunID)
		switch {
		case err == nil:
			boundIssue = declaration.BoundIssue
			return nil
		case errors.Is(err, store.ErrNotFound):
			return nil
		default:
			return err
		}
	}); err != nil {
		return "", fmt.Errorf("derive fallback commit message authority: %w", err)
	}
	if run.SpecDigest != admission.SpecDigest {
		return "", fmt.Errorf(
			"run specification digest %q disagrees with admission %q: %w",
			run.SpecDigest, admission.SpecDigest, domain.ErrParentKeyMismatch,
		)
	}
	spec, err := readVerifiedBlob(ctx, a.Blobs, run.SpecDigest)
	if err != nil {
		return "", fmt.Errorf("read approved specification: %w", err)
	}
	return engine.FallbackCommitMessage(engine.FallbackCommitMessageInput{
		Spec: spec, BoundIssue: boundIssue, RunID: run.ID,
		SpecDigest: run.SpecDigest, Policy: policy,
	}), nil
}

func readVerifiedBlob(
	ctx context.Context,
	blobs *signet.BlobStore,
	digest domain.Digest,
) ([]byte, error) {
	body, err := blobs.OpenContext(ctx, digest)
	if err != nil {
		return nil, err
	}
	hasher := sha256.New()
	var content bytes.Buffer
	_, copyErr := io.Copy(io.MultiWriter(&content, hasher), body)
	closeErr := body.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return nil, err
	}
	got := domain.Digest(contentaddr.Format(hasher.Sum(nil)))
	if got != digest {
		return nil, fmt.Errorf("body hashes to %s, want %s", got, digest)
	}
	return content.Bytes(), nil
}

func (a Authority) productionCommitAuthor(
	ctx context.Context,
	id domain.InvocationID,
	mode domain.OperatingMode,
) (engine.ProductionCommitAuthor, bool, error) {
	var entry store.QueueEntry
	err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, string(id))
		return err
	})
	if mode != domain.ModeUnattended && errors.Is(err, store.ErrNotFound) {
		return engine.ProductionCommitAuthor{}, false, nil
	}
	if err != nil {
		return engine.ProductionCommitAuthor{}, false, fmt.Errorf("load production commit author: %w", err)
	}
	if entry.Kind != engine.KindProductionInvocationRequested {
		if mode != domain.ModeUnattended {
			return engine.ProductionCommitAuthor{}, false, nil
		}
		return engine.ProductionCommitAuthor{}, false, fmt.Errorf(
			"unattended invocation %q has no production ownership marker: %w",
			id, domain.ErrParentKeyMismatch,
		)
	}
	publication, err := engine.ProductionInvocationPublication(entry)
	if err != nil {
		return engine.ProductionCommitAuthor{}, false, fmt.Errorf("authenticate production commit author: %w", err)
	}
	return publication.CommitAuthor, true, nil
}

func (a Authority) invocationCommitAuthor(
	ctx context.Context,
	id domain.InvocationID,
	admission domain.ExecutionAdmission,
) (engine.ProductionCommitAuthor, bool, error) {
	var (
		entry       store.QueueEntry
		publication engine.ProductionPublication
		remediation bool
		feedback    bool
	)
	err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetOutbox(ctx, string(id))
		if err != nil {
			return err
		}
		if entry.Kind == engine.KindOperatorFeedbackInvocationRequested {
			feedback = true
			publication, err = engine.AuthenticateOperatorFeedbackInvocationTransition(
				ctx, tx, entry, admission.RunID, admission.StageID,
			)
			return err
		}
		if entry.Kind != engine.KindRemediationInvocationRequested {
			return nil
		}
		remediation = true
		publication, err = engine.AuthenticateRemediationInvocationTransition(
			ctx, tx, entry, admission.RunID, admission.StageID,
		)
		return err
	})
	if feedback {
		if err != nil {
			return engine.ProductionCommitAuthor{}, false,
				fmt.Errorf("authenticate operator-feedback commit author: %w", err)
		}
		return publication.CommitAuthor, true, nil
	}
	if remediation {
		if err != nil {
			return engine.ProductionCommitAuthor{}, false,
				fmt.Errorf("authenticate remediation commit author: %w", err)
		}
		return publication.CommitAuthor, true, nil
	}
	if err != nil && (admission.OperatingMode == domain.ModeUnattended ||
		!errors.Is(err, store.ErrNotFound)) {
		return engine.ProductionCommitAuthor{}, false, fmt.Errorf(
			"load invocation commit author: %w", err)
	}
	return a.productionCommitAuthor(ctx, id, admission.OperatingMode)
}

func (a Authority) authenticateInvocationCommitAuthorForStart(
	ctx context.Context,
	id domain.InvocationID,
	admission domain.ExecutionAdmission,
	repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	claimed, production, err := a.invocationCommitAuthor(ctx, id, admission)
	if err != nil || !production {
		return claimed, production, err
	}
	binding := productionCommitAuthorAuthenticationBinding{
		repo: repo, appSlug: claimed.AppSlug, botUserID: claimed.BotUserID,
	}
	err = a.StartAuthors.authenticate(id, binding, func() error {
		return a.authenticateProductionCommitAuthorClaim(ctx, repo, claimed, false)
	})
	if err != nil {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return claimed, true, nil
}

func (a Authority) authenticateInvocationCommitAuthorRevalidated(
	ctx context.Context,
	id domain.InvocationID,
	admission domain.ExecutionAdmission,
	repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	claimed, production, err := a.invocationCommitAuthor(ctx, id, admission)
	if err != nil || !production {
		return claimed, production, err
	}
	if err := a.authenticateProductionCommitAuthorClaim(ctx, repo, claimed, true); err != nil {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return claimed, true, nil
}

func (a Authority) authenticateProductionCommitAuthor(
	ctx context.Context,
	id domain.InvocationID,
	mode domain.OperatingMode,
	repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	return a.authenticateProductionCommitAuthorWith(
		ctx, id, mode, repo, false,
	)
}

func (a Authority) authenticateProductionCommitAuthorForStart(
	ctx context.Context,
	id domain.InvocationID,
	mode domain.OperatingMode,
	repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	claimed, production, err := a.productionCommitAuthor(ctx, id, mode)
	if err != nil || !production {
		return claimed, production, err
	}
	binding := productionCommitAuthorAuthenticationBinding{
		repo: repo, appSlug: claimed.AppSlug, botUserID: claimed.BotUserID,
	}
	err = a.StartAuthors.authenticate(id, binding, func() error {
		return a.authenticateProductionCommitAuthorClaim(ctx, repo, claimed, false)
	})
	if err != nil {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return claimed, true, nil
}

func (a Authority) authenticateProductionCommitAuthorRevalidated(
	ctx context.Context,
	id domain.InvocationID,
	mode domain.OperatingMode,
	repo string,
) (engine.ProductionCommitAuthor, bool, error) {
	return a.authenticateProductionCommitAuthorWith(
		ctx, id, mode, repo, true,
	)
}

func (a Authority) authenticateProductionCommitAuthorWith(
	ctx context.Context,
	id domain.InvocationID,
	mode domain.OperatingMode,
	repo string,
	revalidate bool,
) (engine.ProductionCommitAuthor, bool, error) {
	claimed, production, err := a.productionCommitAuthor(ctx, id, mode)
	if err != nil || !production {
		return claimed, production, err
	}
	if err := a.authenticateProductionCommitAuthorClaim(ctx, repo, claimed, revalidate); err != nil {
		return engine.ProductionCommitAuthor{}, false, err
	}
	return claimed, true, nil
}

func (a Authority) authenticateProductionCommitAuthorClaim(
	ctx context.Context,
	repo string,
	claimed engine.ProductionCommitAuthor,
	revalidate bool,
) error {
	if a.CommitAuthors == nil {
		return fmt.Errorf(
			"authenticate production commit author: no App identity resolver: %w",
			publish.ErrAppBotIdentityMismatch,
		)
	}
	var resolved publish.AppBotIdentity
	var err error
	if revalidate {
		resolved, err = a.CommitAuthors.Revalidate(ctx, repo)
	} else {
		resolved, err = a.CommitAuthors.Resolve(ctx, repo)
	}
	if err != nil {
		if commitAuthorUnavailable(err) {
			return fmt.Errorf(
				"authenticate production commit author: %w: %w",
				stage.ErrAuthorityUnavailable, err,
			)
		}
		return fmt.Errorf(
			"authenticate production commit author: %w", err,
		)
	}
	if claimed.AppSlug != resolved.AppSlug || claimed.BotUserID != resolved.BotUserID {
		return fmt.Errorf(
			"authenticate production commit author: durable attribution disagrees with selected App: %w",
			publish.ErrAppBotIdentityMismatch,
		)
	}
	return nil
}

func commitAuthorUnavailable(err error) bool {
	if errors.Is(err, publish.ErrAppBotIdentityMismatch) {
		return false
	}
	var apiErr *publish.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status == http.StatusRequestTimeout ||
			apiErr.Status == http.StatusTooManyRequests ||
			apiErr.Status >= http.StatusInternalServerError
	}
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr)
}

func (a Authority) importTrustProfile(
	ctx context.Context,
	admission domain.ExecutionAdmission,
) (domain.AutomationTrustProfile, error) {
	var profile domain.AutomationTrustProfile
	err := a.Store.Read(ctx, func(tx *store.ReadTx) error {
		if admission.TrustProfileDigest != nil {
			var err error
			profile, err = tx.GetTrustProfile(ctx, *admission.TrustProfileDigest)
			return err
		}
		if admission.OperatingMode != domain.ModeAttendedDev {
			return fmt.Errorf(
				"admission %s under mode %q carries no trust profile: %w",
				admission.ID, admission.OperatingMode, domain.ErrEmptyField,
			)
		}
		var err error
		profile, err = tx.LatestTrustProfile(ctx, admission.Base.Repo)
		return err
	})
	return profile, err
}
