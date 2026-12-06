package publish

import (
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

var ErrTrustProfileDrift = domain.ErrTrustProfileDrift

var ErrUnauthorizedPublication = errors.New("candidate authorization does not permit publication")

var ErrCredentialsInsideStateDir = errors.New("credentials directory overlaps the state directory")

var ErrNoAppCredentials = errors.New("no GitHub App credentials in the keystore")

var ErrNoAppRegistration = errors.New("no GitHub App registration for owner")

var ErrPendingAppAuthority = errors.New("GitHub App registration is pending installation authority")

var ErrLegacyAppMigrationRequired = errors.New("legacy GitHub App credentials require explicit migration")

var ErrUnreadableRegistration = errors.New("GitHub App registration in the keystore is unreadable")

var ErrCredentialPermissions = errors.New("credential path permissions are too permissive")

var ErrRegistrationDenied = errors.New("app manifest registration returned no code")

var ErrAmbiguousAppRegistration = errors.New("multiple GitHub App registrations require an explicit selection")

var ErrAppRegistrationMismatch = errors.New("GitHub App registration metadata does not match the canonical App")

var ErrAppBotIdentityMismatch = errors.New("GitHub App bot identity does not match the selected registration")

var ErrAppVisibilityMismatch = errors.New("GitHub App visibility does not match the recorded registration")

var ErrGrantMismatch = errors.New("installation token grant does not match the request")

var ErrInstallationResolution = errors.New("installation metadata failed validation")

var ErrNoInstallation = errors.New("no GitHub App installation for repository owner")

var ErrAmbiguousInstallation = errors.New("multiple GitHub App installations for repository owner")

var ErrJanitorInactive = errors.New("GitHub App installation janitor is not active")

var ErrJanitorMintHeld = errors.New("installation janitor mint is held")

type JanitorMintHeldError struct {
	InstallationID int64
	HeldUntil      time.Time
}

func (e *JanitorMintHeldError) Error() string {
	return fmt.Sprintf("%v until %s", ErrJanitorMintHeld, e.HeldUntil.UTC().Format(time.RFC3339))
}

func (e *JanitorMintHeldError) Is(target error) bool { return target == ErrJanitorMintHeld }

var ErrInstallationGrantUntrusted = errors.New("installation repository grant is not trusted")

var ErrInstallationAuthoritySnapshot = errors.New("installation authority snapshot is unusable")

var ErrHeadMismatch = errors.New("artifact head binding does not match the candidate head")

var ErrExecutionExportMissing = errors.New("publication source has no execution export")

var ErrExecutionExportHeadMismatch = errors.New("publication source head does not match the execution export")

var ErrHandoffCheckUnsatisfied = errors.New("publication handoff check is not satisfied")

var ErrPublicationConflict = errors.New("existing publication resource conflicts with the candidate")

var ErrInvocationReserved = errors.New("publication invocation is reserved by another owner")

var ErrUngatedPublication = errors.New("candidate head did not pass the publication gate")

var ErrTransportAuthorityClaimed = errors.New("publication authority is already claimed")

var ErrForeignResource = errors.New("pull request on the publication branch does not carry the identity marker")

type ForeignPullRequestError struct {
	Number int
	Branch string
}

func (e *ForeignPullRequestError) Error() string {
	return fmt.Sprintf("pull request #%d occupies branch %s: %v", e.Number, e.Branch, ErrForeignResource)
}

func (e *ForeignPullRequestError) Unwrap() error { return ErrForeignResource }

var ErrSuccessorObservationPending = errors.New("github has not yet caught up with the successor pull request")

var ErrSuccessorPRNotListed = fmt.Errorf("%w: no pull request is listed on the successor branch", ErrSuccessorObservationPending)

var ErrSuccessorPRHeadLagging = fmt.Errorf("%w: the successor pull request does not yet show the pushed head", ErrSuccessorObservationPending)

var ErrGitHubAPI = errors.New("github api request failed")

type APIError struct {
	Status      int
	RequestPath string
	refused     bool
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github api: %s returned status %d", e.RequestPath, e.Status)
}

func (e *APIError) Is(target error) bool { return target == ErrGitHubAPI }

func refusedRead(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.refused
}
