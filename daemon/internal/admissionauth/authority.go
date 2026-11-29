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

// Authority binds private driver state back to the durable admission and
// the trust profile its mode requires at import. The driver's state file is
// replay data, not an authorization source, so every call re-checks it
// against durable and current state. Every entry point first re-checks the
// admission itself, in this order:
//
//   - The recorded admission. Start and import read it under current
//     admission policy (store.ReadTx.GetExecutionAdmission); terminal replay
//     (AuthenticateAdmission, ImportOptionsRecord) authenticates the immutable
//     record without it.
//   - Current backend conformance, before a start or recovery only
//     (AuthenticateStart): an unattended intent starts only when the running
//     backend of the admission's class on the admission's recorded host
//     yields the admission's configuration digest for the admission's image
//     (BackendConfigurationDigestFor), and that configuration's current
//     durable record still authorizes it. A cordoned admission is checked
//     against its host's cordon, a warded one against the ward, so neither
//     starts on the other's configuration or on another host's.
//   - To read a started run's end (AuthenticateCollect), the same, except
//     that an unattended cordoned_host_process run may be read under the
//     configuration its host runs now, when that one's current durable proof
//     covers the admission's capabilities
//     (store.ReadTx.RequireCollectingConfigurationConformant). The admitted
//     configuration's own record must still authorize it, and nothing starts
//     on this check (#3855).
//   - Under current policy, the run's project authority (Projects), read in
//     the same transaction: the admitted base must name the project's
//     current repository, repository ID, and base ref
//     (domain.ErrRepositoryIdentityMismatch), so a task of one project never
//     starts or imports against another's repository.
//   - The resolved policy's digest against the admission and, under current
//     policy, its path allowlist against the project's current allowed
//     paths (AdmittedPathAllowlist): every recorded pattern must still be
//     allowed, and the run keeps its recorded paths.
//   - The start spec against the admission.
//
// AuthenticateStart, AuthenticateCollect, and AuthenticateImport then re-check
// the invocation's marker in the outbox: a specification invocation must carry an
// authenticated specification transition, and an invocation shaped like one
// without its marker fails closed. Any other invocation's commit-author
// claim must match the live GitHub App identity from CommitAuthors, resolved
// at start and cached per invocation in StartAuthors.
//
// ImportOptions and ImportOptionsRecord instead re-check, in order: the trust
// profile (the admission-bound revision, or for attended_dev the
// repository's currently active profile) and its repository against the
// admitted base; the run's specification digest against the admission and
// the specification bytes against that digest, for the fallback commit
// message; the specification marker, which selects the finding profile; and
// the commit author. ImportOptions revalidates the author against the live
// App identity; ImportOptionsRecord reads the durable claim without live
// GitHub authority, so terminal replay survives a restart.
type Authority struct {
	Store *store.Store
	// Blobs serves the approved specification the fallback commit message
	// derives from; import refuses without it.
	Blobs *signet.BlobStore
	// Projects reads a run's project authority: its repository and allowed
	// paths as the project's settings hold them now, so an edit reaches the
	// run's next start or import without a restart (#3209). At start and
	// import, every pattern a run's resolved paths policy recorded must
	// appear in the project's allowed paths exactly (AdmittedPathAllowlist):
	// a wider edit lets an in-flight run continue under its own recorded
	// paths, and a narrower edit that removes a recorded pattern refuses the
	// run until the pattern is restored. Intake keeps exact equality
	// (ResolvedPathAllowlist). Required for start and import; terminal
	// replay reads no current policy and never calls it.
	Projects engine.ProjectAuthoritySource
	// CommitAuthors resolves the live GitHub App identity; without it a
	// production commit-author claim is refused.
	CommitAuthors CommitAuthorResolver
	// StartAuthors caches start-time commit-author authentication per
	// invocation; nil authenticates on every start.
	StartAuthors *CommitAuthorCache
	// BackendConfigurationDigestFor returns the configuration digest the
	// running backend of class yields on host for a writer image: the
	// ward's per image, the cordon's one configuration whatever the image,
	// and "" for a class this process composes no backend for there. An
	// uncordoned class has no configuration on the daemon's host and one per
	// host elsewhere, so the host is part of the question. An unattended
	// start or recovery is refused unless it returns the admission's
	// recorded digest for the admission's host, class, and image, except as
	// AuthenticateCollect allows for a started cordoned run; nil refuses
	// every unattended start and recovery.
	BackendConfigurationDigestFor func(host domain.ExecutionHostID, class domain.RunnerBackendClass, image string) domain.Digest
}

// CommitAuthorResolver resolves the GitHub App identity selected for a
// repository. Both methods authenticate the current App binding; the
// authority calls Resolve at start and Revalidate at the import boundary.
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

// CommitAuthorCache remembers which invocations authenticated their commit
// author at start, keyed by the repository and App identity they
// authenticated against; import forgets the entry. Its zero value is not
// usable; use NewCommitAuthorCache.
type CommitAuthorCache struct {
	mu      sync.Mutex
	entries map[domain.InvocationID]productionCommitAuthorAuthenticationBinding
}

// NewCommitAuthorCache returns an empty cache, bounded to
// maxProductionCommitAuthorAuthentications entries.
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
	// The lock guards only the map. authenticate reaches GitHub through the
	// bot identity lookup, so holding the lock across it would make every
	// invocation's check wait on one repository's slow call; two checks of
	// one invocation at once both authenticate, which is harmless.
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
	// admissionForCollect reads a started run's end. It launches nothing.
	admissionForCollect admissionReadKind = "collect"
	admissionForImport  admissionReadKind = "import"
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
			// Existing attempts bypass fresh admission on replay. Re-run the
			// recording-time conformance check here so an intent admitted under
			// backend configuration A cannot start once this process can no
			// longer run A, or start or recover once A's own current record no
			// longer authorizes it. A started cordoned run's end may be read
			// under the configuration its host runs now, on that one's own
			// proof; every other run recovers only under A. Authenticated
			// released output can only be imported, so its current-policy read
			// omits this launch gate while retaining the admission and path
			// checks.
			if kind == admissionForCollect {
				err = a.requireCollectingConfiguration(ctx, tx, admission)
			} else {
				err = a.requireRunnableConfiguration(admission)
			}
			if err != nil {
				return err
			}
			// The authenticate gate judges A by A's own rows (#3211) and
			// tolerates a recheck of A in progress (a supersession marker for
			// A), so this daemon's re-proof cannot permanently reject an
			// in-flight admission (#761). A failed proof for A still refuses.
			if err := tx.AuthenticateBackendConformant(ctx, admission); err != nil {
				return err
			}
			// An uncordoned launch starts only on a host whose run account
			// is still not the daemon owner's.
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

// currentProject reads the admitted run's project authority in tx and
// refuses an admission whose base no longer names the project's repository,
// repository ID, and base ref.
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

// requireRunnableConfiguration re-checks, for an unattended admission, that
// the running backend of the admission's class yields the admission's
// recorded configuration digest for the admission's image. It is the gate that stops an attempt admitted
// under one configuration from starting in a process that runs another, for
// example after a restart with a changed runtime, daemon binary, or ward
// setting, and from recovering in one, except a started cordoned run
// (requireCollectingConfiguration). The store's gate cannot: it judges each
// configuration by its own rows, so A's passed row still stands after the
// daemon moves to B. The digest is a pure function of this process's
// configuration and the image, so the check reads no proof state; whether
// A is proven is the store's question. Attended admissions bind no digest.
// An attempt the driver never started does not wait here for ever: the
// engine re-admits it under the running configuration before it starts
// (engine.readmitStaleAdmission), and this gate then checks that admission.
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
			admission.ID, admission.BackendConfigurationDigest, admission.Backend, admission.Host(), current, admission.ImageRef,
			domain.ErrAdmissionConfigurationMismatch)
	}
	return nil
}

// requireCollectingConfiguration is requireRunnableConfiguration for reading
// the end of a run that started (#3855). A host's update changes its
// configuration under the runs it holds, and what it says about a run's end
// is then the new configuration's word, so an unattended
// cordoned_host_process run passes when the configuration its host runs now
// has a current passed proof of its own covering the admission's
// capabilities. The class is the admission's, never the start spec's, so a
// ward run and an uncordoned one, whose end includes a device step the proof
// doesn't cover (#3807), keep the exact check.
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

// runningConfiguration is the configuration digest the running backend of the
// admission's class yields on its host for its image, or "" when none is
// composed there.
func (a Authority) runningConfiguration(admission domain.ExecutionAdmission) (domain.Digest, error) {
	if a.BackendConfigurationDigestFor == nil {
		return "", fmt.Errorf("admission %s: no backend configuration to check against: %w",
			admission.ID, domain.ErrAdmissionConfigurationMismatch)
	}
	return a.BackendConfigurationDigestFor(
		admission.Host(), domain.RunnerBackendClass(admission.Backend), string(admission.ImageRef)), nil
}

// ResolvedPathAllowlist is the intake half of the path gate: it binds the
// submitted, digest-addressed policy to the configured containment
// boundary exactly, so new work always records the current allowlist.
// Start and import apply AdmittedPathAllowlist instead.
func ResolvedPathAllowlist(
	policy domain.ResolvedPolicy, admittedDigest domain.Digest, configured []string,
) ([]string, error) {
	// A digest disagreement is record corruption and stays fatal. Every other
	// verdict here compares the durable policy against this daemon's current
	// -allowed-paths, so it is a configuration verdict: it must fail closed
	// without starting the writer, and it must not end the reconcile loop,
	// because an operator reconfiguring the boundary resolves it without
	// touching the recorded attempt (engine.MutableAdmissionPolicyRefusal).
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

// AdmittedPathAllowlist is the start and import half of the path gate. It
// lets a run admitted under an older allowlist continue when the operator
// has since widened it: every pattern the run recorded must appear,
// pattern for pattern, in this daemon's configured allowlist, and it
// returns the recorded patterns, so the run imports under its own paths,
// never the wider configured ones. A narrower edit that removes a recorded
// pattern refuses the run with ErrPathBoundaryMismatch, a configuration
// verdict that holds the attempt until the pattern is restored
// (engine.MutableAdmissionPolicyRefusal). The match is by exact pattern
// with no glob reasoning: a configured "daemon/**" does not cover a
// recorded "daemon/internal/**", since proving one glob contains another
// is a containment question this gate doesn't answer. A digest
// disagreement stays record corruption, as in ResolvedPathAllowlist.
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

// AuthenticateCollect authenticates reading the end of a run that started. It
// is AuthenticateStart with requireCollectingConfiguration in place of
// requireRunnableConfiguration, and it authorizes no launch: a caller that
// would launch calls AuthenticateStart first.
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
	// A specification run imports under the specification finding profile: it
	// publishes a typed JSON result, never workspace content, so incidental
	// investigation debris must not definitively fail the invocation (#768).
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

// ProtectedPatterns lists the patterns whose edit would fail the invocation
// at import under publish_strict, from the trust profile ImportOptions would
// apply. It informs the writer's prompt only: it authorizes nothing, and
// ImportOptions derives the import's own patterns again at import. An attended
// admission reads the repository's latest profile, so an owner re-approval
// during the run can leave the writer's list stale; the import gate decides.
func (a Authority) ProtectedPatterns(
	ctx context.Context, id domain.InvocationID, spec exec.StartSpec,
) ([]string, error) {
	admission, _, err := a.admission(ctx, id, spec, admissionForExecution)
	if err != nil {
		return nil, err
	}
	return a.protectedPatterns(ctx, admission, spec)
}

// protectedPatterns derives the list for an authenticated admission. An
// attended admission binds no profile, and its repository may have none
// approved yet; import then waits for one, and start must not refuse a run
// that admission accepted. The built-in patterns apply under every profile,
// so they are the list until one is approved.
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

// applySpecificationFindingProfile sets the specification finding profile when
// the invocation is an authenticated specification one, so both the live import
// and its terminal replay reconstruct the same profile from the same durable
// marker (the omitempty field keeps a non-specification policy byte-identical).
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
	// Reconstruct the same specification profile the live import used, from the
	// same durable specification marker, so the replayed ImportOptions match.
	if err := a.applySpecificationFindingProfile(ctx, id, admission, &opts); err != nil {
		return importer.Options{}, err
	}
	// This reconstructs an already-completed import from immutable records.
	// App attribution was authenticated before the actual import; requiring
	// live GitHub authority here would strand terminal replay after a restart.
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

// invocationCommitAuthor authenticates the durable marker for either an
// initial production invocation or a remediation invocation. Remediation
// inherits only the original production request's commit-author claim after
// the complete review/adjudication transition is reconstructed in this same
// store snapshot.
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

// commitAuthorUnavailable reports whether a resolver failure means GitHub
// couldn't be reached, so the commit author's verdict is unknown rather than
// refused: a transport failure, a timeout, or a 408, 429, or 5xx answer. An
// identity mismatch is always a refusal, whatever else it wraps. A 403,
// secondary rate limits included, stays a refusal too: a permanent one (a
// suspended App, say) would otherwise retry without a bound and never raise
// the quarantine's health item. Any other failure is a refusal, so this
// classifies only what it names.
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
