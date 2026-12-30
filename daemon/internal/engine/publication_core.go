package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/fakepublication"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"golang.org/x/sys/unix"
)

var ErrForeignPublicationCheckout = errors.New("publication checkout belongs to a different transport")

type PublicationCheckout interface {
	Dir() string
	BaseSHA() string
	BaseRef() string
	Repo() string
}

type PublicationTransport interface {
	FetchBase(ctx context.Context, repo, baseRef, baseSHA, dir string) (PublicationCheckout, error)
	RetainWorktree(ctx context.Context, checkout PublicationCheckout, dest, headSHA string) error
	PushHead(ctx context.Context, checkout PublicationCheckout, gated publish.GatedHead) (publish.PushResult, error)
	FetchHead(ctx context.Context, checkout PublicationCheckout, branch, headSHA string) (publish.HeadFetch, error)
	ProspectiveMerge(ctx context.Context, checkout PublicationCheckout, headSHA string) (string, error)
}

type GitPublicationTransport struct {
	transport *publish.Transport
}

type gitPublicationCheckout struct {
	checkout publish.Checkout
	owner    *GitPublicationTransport
}

func (c gitPublicationCheckout) Dir() string     { return c.checkout.Dir() }
func (c gitPublicationCheckout) BaseSHA() string { return c.checkout.BaseSHA() }
func (c gitPublicationCheckout) BaseRef() string { return c.checkout.BaseRef() }
func (c gitPublicationCheckout) Repo() string    { return c.checkout.Repo() }

func NewGitPublicationTransport(transport *publish.Transport) (*GitPublicationTransport, error) {
	if transport == nil {
		return nil, errors.New("publication transport: nil git transport")
	}
	return &GitPublicationTransport{transport: transport}, nil
}

func (t *GitPublicationTransport) DeleteBranch(ctx context.Context, repo string, repositoryID int64, token publish.InstallationToken, effect domain.AutomationEffect, guard func(func() error) error) error {
	if t == nil || t.transport == nil {
		return errors.New("publication transport: nil git transport")
	}
	return t.transport.DeleteBranch(ctx, repo, repositoryID, token, effect, guard)
}

func (t *GitPublicationTransport) FetchBase(
	ctx context.Context,
	repo, baseRef, baseSHA, dir string,
) (PublicationCheckout, error) {
	if t == nil || t.transport == nil {
		return nil, errors.New("publication transport: nil git transport")
	}
	checkout, err := t.transport.FetchBase(ctx, repo, baseRef, baseSHA, dir)
	if err != nil {
		return nil, err
	}
	return gitPublicationCheckout{checkout: checkout, owner: t}, nil
}

func (t *GitPublicationTransport) RetainWorktree(
	ctx context.Context, checkout PublicationCheckout, dest, headSHA string,
) error {
	if t == nil || t.transport == nil {
		return errors.New("publication transport: nil git transport")
	}
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return ErrForeignPublicationCheckout
	}
	return t.transport.RetainWorktree(ctx, sealed.checkout.Dir(), dest, headSHA)
}

func (t *GitPublicationTransport) PushHead(
	ctx context.Context,
	checkout PublicationCheckout,
	gated publish.GatedHead,
) (publish.PushResult, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return publish.PushResult{}, ErrForeignPublicationCheckout
	}
	return t.transport.PushHead(ctx, sealed.checkout, gated)
}

func (t *GitPublicationTransport) FetchHead(
	ctx context.Context, checkout PublicationCheckout, branch, headSHA string,
) (publish.HeadFetch, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return publish.HeadFetch{}, ErrForeignPublicationCheckout
	}
	return t.transport.FetchHead(ctx, sealed.checkout, branch, headSHA)
}

func (t *GitPublicationTransport) ProspectiveMerge(
	ctx context.Context, checkout PublicationCheckout, headSHA string,
) (string, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return "", ErrForeignPublicationCheckout
	}
	return t.transport.ProspectiveMerge(ctx, sealed.checkout, headSHA)
}

func (t *GitPublicationTransport) ProspectiveMergeOnto(
	ctx context.Context, checkout PublicationCheckout, baseSHA, headSHA string,
) (string, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return "", ErrForeignPublicationCheckout
	}
	return t.transport.ProspectiveMergeOnto(ctx, sealed.checkout, baseSHA, headSHA)
}

type RebaseProofTransport interface {
	FetchPullHead(ctx context.Context, checkout PublicationCheckout, prNumber int, headSHA, reviewedHeadSHA string) error
	ProveRebase(ctx context.Context, checkout PublicationCheckout, reviewedBase, reviewedHead, newHead string) (publish.RebaseProof, error)
}

var _ RebaseProofTransport = (*GitPublicationTransport)(nil)

func (t *GitPublicationTransport) FetchPullHead(
	ctx context.Context, checkout PublicationCheckout, prNumber int, headSHA, reviewedHeadSHA string,
) error {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return ErrForeignPublicationCheckout
	}
	return t.transport.FetchPullHead(ctx, sealed.checkout, prNumber, headSHA, reviewedHeadSHA)
}

func (t *GitPublicationTransport) ProveRebase(
	ctx context.Context, checkout PublicationCheckout, reviewedBase, reviewedHead, newHead string,
) (publish.RebaseProof, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return publish.RebaseProof{}, ErrForeignPublicationCheckout
	}
	return t.transport.ProveRebase(ctx, sealed.checkout, reviewedBase, reviewedHead, newHead)
}

func (t *GitPublicationTransport) UpdateHead(ctx context.Context, checkout PublicationCheckout, gated publish.GatedUpdate) (publish.PushResult, error) {
	sealed, ok := checkout.(gitPublicationCheckout)
	if !ok || sealed.owner != t {
		return publish.PushResult{}, ErrForeignPublicationCheckout
	}
	return t.transport.UpdateHead(ctx, sealed.checkout, gated)
}

type attentionService interface {
	PutItem(context.Context, domain.AttentionItem) error
	OpenEffectProposalItem(context.Context, domain.ProposalInstanceID, domain.ProspectiveMerge) (domain.AttentionItem, error)
	OpenEffectProposalNotice(context.Context, domain.ProposalInstanceID, domain.ProspectiveMerge) (domain.AttentionItem, error)
}

type ArtifactStore interface {
	Put(domain.Digest, io.Reader) (bool, error)
	Open(domain.Digest) (io.ReadCloser, error)
}

func validatePublicationCheckoutBinding(
	checkout PublicationCheckout,
	repo, baseRef, baseSHA, requestedDir string,
	requestedParent fs.FileInfo,
) (string, error) {
	value := reflect.ValueOf(checkout)
	if checkout == nil ||
		((value.Kind() == reflect.Chan || value.Kind() == reflect.Func ||
			value.Kind() == reflect.Interface || value.Kind() == reflect.Map ||
			value.Kind() == reflect.Pointer || value.Kind() == reflect.Slice) &&
			value.IsNil()) {
		return "", fmt.Errorf("transport returned a nil checkout: %w", domain.ErrParentKeyMismatch)
	}
	if checkout.Repo() != repo || checkout.BaseRef() != baseRef ||
		checkout.BaseSHA() != baseSHA {
		return "", fmt.Errorf("transport checkout disagrees with task: %w", domain.ErrParentKeyMismatch)
	}
	parent, err := os.Stat(filepath.Dir(requestedDir))
	if err != nil {
		return "", fmt.Errorf("stat requested checkout parent: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if requestedParent == nil || !os.SameFile(requestedParent, parent) {
		return "", fmt.Errorf(
			"transport replaced requested checkout parent: %w", domain.ErrParentKeyMismatch,
		)
	}
	requestedInfo, err := os.Lstat(requestedDir)
	if err != nil {
		return "", fmt.Errorf("stat requested checkout directory: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if requestedInfo.Mode()&os.ModeSymlink != 0 || !requestedInfo.IsDir() {
		return "", fmt.Errorf(
			"transport checkout path is not a real directory: %w", domain.ErrParentKeyMismatch,
		)
	}
	requested, err := filepath.EvalSymlinks(requestedDir)
	if err != nil {
		return "", fmt.Errorf("resolve requested checkout directory: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	returned, err := filepath.EvalSymlinks(checkout.Dir())
	if err != nil {
		return "", fmt.Errorf("resolve returned checkout directory: %w",
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if filepath.Clean(returned) != filepath.Clean(requested) {
		return "", fmt.Errorf(
			"transport checkout directory %q, want %q: %w",
			returned, requested, domain.ErrParentKeyMismatch,
		)
	}
	return requested, nil
}

type publicationBaseFetchError struct{ err error }

func (e *publicationBaseFetchError) Error() string { return e.err.Error() }
func (e *publicationBaseFetchError) Unwrap() error { return e.err }

func (w *productionPublicationWorkflow) fetchAdmittedBase(
	ctx context.Context, scratch string, base domain.BaseRevision,
) (PublicationCheckout, string, error) {
	parentInfo, err := os.Stat(scratch)
	if err != nil {
		return nil, "", err
	}
	dir := filepath.Join(scratch, "checkout")
	checkout, err := w.transport.FetchBase(ctx, base.Repo, base.BaseRef, base.BaseSHA, dir)
	if err != nil {
		return nil, "", &publicationBaseFetchError{err: err}
	}
	checkoutDir, err := validatePublicationCheckoutBinding(
		checkout, base.Repo, base.BaseRef, base.BaseSHA, dir, parentInfo,
	)
	if err != nil {
		return nil, "", err
	}
	return checkout, checkoutDir, nil
}

func acquirePublicationLock(
	ctx context.Context,
	lockDir, key string,
) (func() error, error) {
	digest := sha256.Sum256([]byte(key))
	lockPath := filepath.Join(lockDir, hex.EncodeToString(digest[:])+".lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // fixed digest name under daemon-owned work directory
	if err != nil {
		return nil, fmt.Errorf("open publication lock: %w", err)
	}
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() error {
				return errors.Join(unix.Flock(int(lock.Fd()), unix.LOCK_UN), lock.Close())
			}, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = lock.Close()
			return nil, fmt.Errorf("lock publication: %w", err)
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = lock.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func publicationIdentity(candidate publish.Candidate) (publish.Identity, error) {
	digests := make([]domain.Digest, len(candidate.Artifacts))
	for i, artifact := range candidate.Artifacts {
		digests[i] = artifact.Digest
	}
	return publish.DeriveIdentity(publish.IdentityInput{
		Repo: candidate.Repo, BaseRef: candidate.BaseRef,
		SourceHeadSHA: candidate.HeadSHA, ArtifactDigests: digests,
		RecipeDigest: candidate.RecipeDigest,
	})
}

func compatibleTerminalItem(expected, current domain.AttentionItem) bool {
	if expected.Subject.TaskID == nil {
		expected.Subject.TaskID = current.Subject.TaskID
	}
	expected.CreatedAt = current.CreatedAt
	normalized := current
	normalized.DisplayNames = expected.DisplayNames
	legacyPublishBlock := current.PublishBlock == nil && expected.PublishBlock != nil
	if legacyPublishBlock {
		normalized.PublishBlock = expected.PublishBlock
	}
	normalized.ItemVersion = expected.ItemVersion
	normalized.Status = expected.Status
	normalized.DecidedAt = expected.DecidedAt
	normalized.Conclusion = expected.Conclusion
	normalized.Timing = expected.Timing
	normalized.ReadinessInvalidation = expected.ReadinessInvalidation
	normalized.ElapsedDeadlines = expected.ElapsedDeadlines
	normalized.RequiredCheck = expected.RequiredCheck
	normalized.Recommendation = expected.Recommendation
	normalized.DecisionSurface = expected.DecisionSurface
	if !reflect.DeepEqual(normalized, expected) {
		return false
	}
	if legacyPublishBlock {
		expected.PublishBlock = nil
	}
	current.Recommendation = expected.Recommendation
	current.DecisionSurface = expected.DecisionSurface
	current.Timing = expected.Timing
	current.DisplayNames = expected.DisplayNames
	current.PublishBlock = expected.PublishBlock
	if reflect.DeepEqual(current, expected) {
		return true
	}
	err := domain.ValidateAttentionItemTransition(expected, current)
	return err == nil || (current.Conclusion == nil && errors.Is(err, domain.ErrConclusionMissing))
}

func readyItemID(runID domain.RunID) domain.ItemID {
	return fakepublication.ReadyItemID(runID)
}

func blockedItemID(runID domain.RunID) domain.ItemID {
	return fakepublication.BlockedItemID(runID)
}

func candidateFindings(
	importFindings []importer.Finding,
	verifyFindings []verify.Finding,
	stance domain.AutomationChangePolicy,
) []domain.CandidateFinding {
	out := make([]domain.CandidateFinding, 0, len(importFindings)+len(verifyFindings))
	for _, finding := range importFindings {
		out = append(out, finding.Candidate(stance))
	}
	return append(out, verificationCandidateFindings(verifyFindings)...)
}

func verificationCandidateFindings(verifyFindings []verify.Finding) []domain.CandidateFinding {
	out := make([]domain.CandidateFinding, 0, len(verifyFindings))
	for _, finding := range verifyFindings {
		category := domain.ControlPlaneVerificationRecipes
		out = append(out, domain.CandidateFinding{
			Class: domain.FindingClassControlPlane, Category: &category,
			Origin: domain.FindingOriginVerification, Kind: string(finding.Kind),
			Path: finding.Path, PathHex: finding.PathHex, Detail: finding.Detail,
			Disposition: domain.DispositionBlocking,
		})
	}
	return out
}

func digestJSON(value any) (domain.Digest, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return digestBytes(payload), nil
}

func digestBytes(payload []byte) domain.Digest {
	sum := sha256.Sum256(payload)
	return domain.Digest(contentaddr.Format(sum[:]))
}

func validCommitSHA(sha string) bool {
	if len(sha) != 40 {
		return false
	}
	for _, r := range sha {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func verifyArtifactBlob(store ArtifactStore, artifact domain.Artifact) error {
	body, err := store.Open(artifact.Digest)
	if err != nil {
		return fmt.Errorf("open candidate checkpoint artifact %s: %w", artifact.ID, err)
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, body)
	closeErr := body.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return fmt.Errorf("read candidate checkpoint artifact %s: %w", artifact.ID, err)
	}
	got := domain.Digest(contentaddr.Format(hasher.Sum(nil)))
	if got != artifact.Digest {
		return fmt.Errorf(
			"candidate checkpoint artifact %s body hashes to %s, want %s",
			artifact.ID, got, artifact.Digest,
		)
	}
	return nil
}

func loadArtifactBlob(
	store ArtifactStore,
	digest domain.Digest,
) ([]byte, error) {
	body, err := store.Open(digest)
	if err != nil {
		return nil, fmt.Errorf("open body: %w", err)
	}
	hasher := sha256.New()
	var content bytes.Buffer
	_, copyErr := io.Copy(io.MultiWriter(&content, hasher), body)
	closeErr := body.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	got := domain.Digest(contentaddr.Format(hasher.Sum(nil)))
	if got != digest {
		return nil, fmt.Errorf(
			"body hashes to %s, want %s: %w", got, digest, domain.ErrParentKeyMismatch)
	}
	return content.Bytes(), nil
}

func isDefinitiveTrustRefusal(err error) bool {
	return errors.Is(err, publish.ErrTrustProfileDrift) ||
		errors.Is(err, publish.ErrHandoffCheckUnsatisfied)
}

func boolCount(v bool) int {
	if v {
		return 1
	}
	return 0
}
