package credential

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type CodexAccessReader struct {
	Store *store.Store
	Auth  CodexAuthConfig
}

type CodexAdmissionGeneration struct {
	EnrollmentID domain.ClientEnrollmentID
	Generation   int
}

type CodexAccessRequest struct {
	Launch    CodexAuthLaunch
	Admission *CodexAdmissionGeneration
}

func (r CodexAccessReader) Snapshot(
	ctx context.Context, req CodexAccessRequest,
) (_ runnerio.CodexAccessSnapshot, retErr error) {
	var empty runnerio.CodexAccessSnapshot
	launch := req.Launch
	if launch.AuthMode != runnerio.CodexAuthSubscription {
		return empty, fmt.Errorf(
			"%w: a cordoned Codex launch runs only on a subscription identity, not %q",
			runnerio.ErrInvalidCodexReviewSpec, launch.AuthMode)
	}
	if r.Store == nil {
		return empty, fmt.Errorf("%w: the Codex access reader needs the daemon store", runnerio.ErrInvalidCodexReviewSpec)
	}
	admitted, err := r.admittedGeneration(ctx, req)
	if err != nil {
		return empty, err
	}
	guard, err := AcquireCodexAuth(ctx, r.Auth, launch)
	if err != nil {
		return empty, err
	}
	defer func() { retErr = errors.Join(retErr, guard.Release(ctx)) }()
	if err := guard.VerifyAdmission(ctx, launch); err != nil {
		return empty, err
	}
	resolved, hostBody, _, err := ReadPrivateFile(r.Auth.InputRoot, launch.AuthSnapshot, runnerio.MaxCodexAuthSnapshotBytes)
	if err != nil {
		return empty, fmt.Errorf("%w: auth snapshot: %w", runnerio.ErrInvalidCodexReviewSpec, err)
	}
	defer clear(hostBody)
	rechecked, err := r.admittedGeneration(ctx, req)
	if err != nil {
		return empty, err
	}
	if rechecked.EnrollmentID != admitted.EnrollmentID || rechecked.Ordinal != admitted.Ordinal ||
		rechecked.AuthStoreVolume != resolved {
		return empty, fmt.Errorf(
			"%w: identity %q's enrollment generation or store changed while its access was read",
			runnerio.ErrInvalidCodexReviewSpec, launch.AuthIdentityID)
	}
	host, _, err := runnerio.InspectCodexHostAuth(launch.AuthMode, hostBody)
	if err != nil || host.Tokens == nil || host.Tokens.AccountID == nil || *host.Tokens.AccountID != admitted.AccountBinding {
		return empty, fmt.Errorf(
			"%w: identity %q's host store is not signed in to its enrolled account",
			runnerio.ErrInvalidCodexReviewSpec, launch.AuthIdentityID)
	}
	agentBody, _, err := CodexAgentAuthSnapshot(launch.AuthMode, hostBody)
	if err != nil {
		return empty, fmt.Errorf("%w: auth snapshot: %w", runnerio.ErrInvalidCodexReviewSpec, err)
	}
	defer clear(agentBody)
	snapshot, err := runnerio.NewCodexAccessSnapshot(agentBody)
	if err != nil {
		return empty, err
	}
	if err := codexAccessCoversDeadline(ctx, r.Auth, launch.AuthIdentityID, snapshot.Expires()); err != nil {
		return empty, err
	}
	if err := guard.Verify(ctx); err != nil {
		return empty, err
	}
	return snapshot, nil
}

func (r CodexAccessReader) admittedGeneration(
	ctx context.Context, req CodexAccessRequest,
) (domain.EnrollmentGeneration, error) {
	id := req.Launch.AuthIdentityID
	refuse := func(reason string) error {
		return fmt.Errorf("%w: identity %q %s", runnerio.ErrInvalidCodexReviewSpec, id, reason)
	}
	var generation domain.EnrollmentGeneration
	err := r.Store.Read(ctx, func(tx *store.ReadTx) error {
		identity, err := tx.GetAuthIdentity(ctx, id)
		if err != nil {
			return codexOperationalCheckf(runnerio.CheckCredentialSeparation, "read Codex auth identity %q: %v", id, err)
		}
		if !identity.Enabled || identity.Provider != domain.AuthProviderOpenAI || identity.AccountBinding == "" {
			return refuse("is not an enabled OpenAI subscription bound to an account")
		}
		enrollment, err := codexAccessEnrollment(ctx, tx, id, req.Admission)
		if err != nil {
			return err
		}
		if enrollment.CredentialMode != domain.CredentialSubscriptionContained ||
			!enrollment.SupportsReadOnlyAuthSnapshot || enrollment.AccountBinding != identity.AccountBinding {
			return refuse("has no contained subscription enrollment on its account")
		}
		generation, err = tx.CurrentEnrollmentGeneration(ctx, enrollment.ID)
		if err != nil {
			return codexOperationalCheckf(runnerio.CheckCredentialSeparation, "read identity %q's enrollment generation: %v", id, err)
		}
		if generation.AccountBinding != enrollment.AccountBinding ||
			(req.Admission != nil && generation.Ordinal != req.Admission.Generation) {
			return refuse("was admitted on an enrollment generation that is no longer current")
		}
		var marked *domain.GenerationIntegrityMarkedError
		if err := tx.RequireGenerationUnmarked(ctx, enrollment.ID, generation.Ordinal); errors.As(err, &marked) {
			return refuse("has a current enrollment generation marked damaged")
		} else if err != nil {
			return codexOperationalCheckf(runnerio.CheckCredentialSeparation, "read identity %q's generation marks: %v", id, err)
		}
		return nil
	})
	return generation, err
}

func codexAccessEnrollment(
	ctx context.Context, tx *store.ReadTx, id domain.AuthIdentityID, admitted *CodexAdmissionGeneration,
) (domain.ClientEnrollment, error) {
	if admitted != nil {
		enrollment, err := tx.GetClientEnrollment(ctx, admitted.EnrollmentID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return domain.ClientEnrollment{}, codexOperationalCheckf(
				runnerio.CheckCredentialSeparation, "read identity %q's admitted enrollment: %v", id, err)
		}
		if err != nil || enrollment.AuthIdentityID != id || !codexSubscriptionEnrollment(enrollment) {
			return domain.ClientEnrollment{}, fmt.Errorf(
				"%w: identity %q was admitted on an enrollment that is not its Codex subscription",
				runnerio.ErrInvalidCodexReviewSpec, id)
		}
		return enrollment, nil
	}
	enrollments, err := tx.ListClientEnrollments(ctx, id)
	if err != nil {
		return domain.ClientEnrollment{}, codexOperationalCheckf(
			runnerio.CheckCredentialSeparation, "list identity %q's enrollments: %v", id, err)
	}
	var found []domain.ClientEnrollment
	for _, enrollment := range enrollments {
		if codexSubscriptionEnrollment(enrollment) {
			found = append(found, enrollment)
		}
	}
	if len(found) != 1 {
		return domain.ClientEnrollment{}, fmt.Errorf(
			"%w: identity %q has %d Codex subscription enrollments, not one",
			runnerio.ErrInvalidCodexReviewSpec, id, len(found))
	}
	return found[0], nil
}

func codexSubscriptionEnrollment(e domain.ClientEnrollment) bool {
	return e.HarnessClient == domain.HarnessClientCodexCLI && e.AuthMethod == domain.AuthMethodOAuth
}

func codexAccessCoversDeadline(
	ctx context.Context, cfg CodexAuthConfig, id domain.AuthIdentityID, expires time.Time,
) error {
	until := cfg.Now()
	if deadline, ok := ctx.Deadline(); ok && deadline.After(until) {
		until = deadline
	}
	if expires.Sub(until) < cfg.AccessTokenLifetimeFloor {
		return fmt.Errorf(
			"%w: identity %q access token expires at %s, before %s plus the floor %s",
			runnerio.ErrInvalidCodexReviewSpec, id, expires.UTC().Format(time.RFC3339),
			until.UTC().Format(time.RFC3339), cfg.AccessTokenLifetimeFloor)
	}
	return nil
}

func ClassifyCodexLaunchFailure(err error) domain.ReviewFailureClass {
	switch {
	case errors.Is(err, reviewjournal.ErrCodexReviewOperational):
		return domain.ReviewFailureTransient
	case errors.Is(err, runnerio.ErrConformance):
		return domain.ReviewFailureContradiction
	case errors.Is(err, runnerio.ErrInvalidCodexReviewSpec):
		return domain.ReviewFailureConfiguration
	}
	return domain.ReviewFailureTransient
}
