package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	installationPageSize = 100
	installationMaxPages = 100
)

type InstallationBinding struct {
	RegistrationID      int64
	RegistrationOwner   string
	RegistrationOwnerID int64
	InstallationID      int64
	Account             string
	AccountID           int64
}

type ResolutionFailureReason string

const (
	ResolutionPrivateMultipleInstallations ResolutionFailureReason = "private_registration_has_multiple_installations"
	ResolutionIdentityMismatch             ResolutionFailureReason = "installation_identity_mismatch"
	ResolutionRepositorySelectionMismatch  ResolutionFailureReason = "installation_repository_selection_mismatch"
	ResolutionDuplicateInstallation        ResolutionFailureReason = "duplicate_installation_identity"
	ResolutionPrivateOwnerMismatch         ResolutionFailureReason = "private_installation_owner_mismatch"
)

var AllResolutionFailureReasons = []ResolutionFailureReason{
	ResolutionPrivateMultipleInstallations,
	ResolutionIdentityMismatch,
	ResolutionRepositorySelectionMismatch,
	ResolutionDuplicateInstallation,
	ResolutionPrivateOwnerMismatch,
}

func (r ResolutionFailureReason) valid() bool {
	switch r {
	case ResolutionPrivateMultipleInstallations,
		ResolutionIdentityMismatch,
		ResolutionRepositorySelectionMismatch,
		ResolutionDuplicateInstallation,
		ResolutionPrivateOwnerMismatch:
		return true
	default:
		return false
	}
}

type ResolutionFailure struct {
	RegistrationID int64
	ExpectedOwner  string
	Reason         ResolutionFailureReason
}

func (e *ResolutionFailure) Error() string {
	if !e.Reason.valid() {
		return fmt.Sprintf("installation resolution: registration %d for owner %q: invalid failure reason",
			e.RegistrationID, e.ExpectedOwner)
	}
	return fmt.Sprintf("installation resolution: registration %d for owner %q: %s",
		e.RegistrationID, e.ExpectedOwner, e.Reason)
}

func (e *ResolutionFailure) Is(target error) bool { return target == ErrInstallationResolution }

type InstallationResolver struct {
	keystore *Keystore
	client   *http.Client
	baseURL  string
	now      func() time.Time
	janitor  JanitorStatus
}

type resolverJanitorFaultSource interface {
	RegistrationFaults() []JanitorRegistrationFault
}

type resolverJanitorChurnSource interface {
	ChurningRegistrations() []JanitorRegistrationChurn
}

type resolverJanitorIncompleteSource interface {
	IncompleteRegistrations() []JanitorRegistrationIncomplete
}

type resolverJanitorAwaiter interface {
	AwaitActiveFor(registrationID int64) bool
}

type resolverJanitorRepositoryAwaiter interface {
	AwaitAllowsRepository(registrationID, installationID, repositoryID int64) bool
}

func NewInstallationResolver(ks *Keystore, client *http.Client, baseURL string, now func() time.Time) *InstallationResolver {
	return &InstallationResolver{keystore: ks, client: noRedirect(client), baseURL: strings.TrimRight(baseURL, "/"), now: now}
}

func NewInstallationResolverWithJanitor(
	ks *Keystore,
	client *http.Client,
	baseURL string,
	now func() time.Time,
	janitor JanitorStatus,
) *InstallationResolver {
	return &InstallationResolver{
		keystore: ks,
		client:   noRedirect(client),
		baseURL:  strings.TrimRight(baseURL, "/"),
		now:      now,
		janitor:  janitor,
	}
}

type installationResponse struct {
	ID                  int64  `json:"id"`
	AppID               int64  `json:"app_id"`
	TargetID            int64  `json:"target_id"`
	RepositorySelection string `json:"repository_selection"`
	Account             struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"account"`
}

func (r *InstallationResolver) Resolve(ctx context.Context, owner string) (InstallationBinding, error) {
	return r.resolve(ctx, owner, 0)
}

func (r *InstallationResolver) ResolveRegistration(
	ctx context.Context,
	owner string,
	registrationID int64,
) (InstallationBinding, error) {
	if registrationID <= 0 {
		return InstallationBinding{}, fmt.Errorf(
			"installation resolution: registration id %d is invalid",
			registrationID,
		)
	}
	return r.resolve(ctx, owner, registrationID)
}

func (r *InstallationResolver) resolve(
	ctx context.Context,
	owner string,
	registrationID int64,
) (InstallationBinding, error) {
	if err := validateOwnerLogin(owner); err != nil {
		return InstallationBinding{}, fmt.Errorf("installation resolution: %w", err)
	}
	if r == nil || r.keystore == nil || r.client == nil || r.now == nil {
		return InstallationBinding{}, errors.New("installation resolution: nil dependency")
	}
	apps, err := r.keystore.ListApps()
	if err != nil {
		return InstallationBinding{}, fmt.Errorf("installation resolution: %w", err)
	}
	if len(apps) == 0 {
		return InstallationBinding{}, fmt.Errorf("installation resolution: %w", ErrNoAppCredentials)
	}
	if registrationID > 0 {
		selected := make([]AppCredentials, 0, 1)
		for _, app := range apps {
			if app.AppID == registrationID {
				selected = append(selected, app)
			}
		}
		if len(selected) == 0 {
			return InstallationBinding{}, fmt.Errorf(
				"installation resolution: registration %d: %w",
				registrationID,
				ErrNoAppRegistration,
			)
		}
		if len(selected) > 1 {
			return InstallationBinding{}, fmt.Errorf(
				"installation resolution: registration %d is duplicated: %w",
				registrationID,
				ErrAmbiguousAppRegistration,
			)
		}
		apps = selected
	}
	covered := slices.ContainsFunc(apps, func(app AppCredentials) bool {
		return r.janitor != nil && r.janitor.ActiveFor(app.AppID)
	}) || slices.ContainsFunc(apps, func(app AppCredentials) bool {
		return janitorActiveFor(r.janitor, app.AppID)
	})
	if !covered {
		registrationIDs := make([]int64, len(apps))
		for i, app := range apps {
			registrationIDs[i] = app.AppID
		}
		return InstallationBinding{}, &uncoveredRegistrationError{janitorInactiveError(r.janitor, registrationIDs...)}
	}

	var matches []InstallationBinding
	for _, app := range apps {
		installations, err := r.installations(ctx, app)
		if err != nil {
			return InstallationBinding{}, err
		}
		if app.Visibility == AppVisibilityPrivate && len(installations) > 1 {
			return InstallationBinding{}, &ResolutionFailure{
				RegistrationID: app.AppID,
				ExpectedOwner:  app.Owner,
				Reason:         ResolutionPrivateMultipleInstallations,
			}
		}
		seen := make(map[int64]struct{}, len(installations))
		for _, installation := range installations {
			if installation.RepositorySelection != "selected" {
				return InstallationBinding{}, &ResolutionFailure{
					RegistrationID: app.AppID,
					ExpectedOwner:  expectedInstallationOwner(app, owner),
					Reason:         ResolutionRepositorySelectionMismatch,
				}
			}
			if installation.ID <= 0 || installation.AppID != app.AppID ||
				installation.Account.ID <= 0 || installation.TargetID != installation.Account.ID ||
				validateOwnerLogin(installation.Account.Login) != nil {
				return InstallationBinding{}, &ResolutionFailure{
					RegistrationID: app.AppID,
					ExpectedOwner:  expectedInstallationOwner(app, owner),
					Reason:         ResolutionIdentityMismatch,
				}
			}
			if _, exists := seen[installation.ID]; exists {
				return InstallationBinding{}, &ResolutionFailure{
					RegistrationID: app.AppID,
					ExpectedOwner:  expectedInstallationOwner(app, owner),
					Reason:         ResolutionDuplicateInstallation,
				}
			}
			seen[installation.ID] = struct{}{}

			if app.Visibility == AppVisibilityPrivate &&
				(!strings.EqualFold(installation.Account.Login, app.Owner) || installation.Account.ID != app.OwnerID) {
				return InstallationBinding{}, &ResolutionFailure{
					RegistrationID: app.AppID,
					ExpectedOwner:  app.Owner,
					Reason:         ResolutionPrivateOwnerMismatch,
				}
			}
			if !strings.EqualFold(installation.Account.Login, owner) {
				continue
			}
			matches = append(matches, InstallationBinding{
				RegistrationID:      app.AppID,
				RegistrationOwner:   app.Owner,
				RegistrationOwnerID: app.OwnerID,
				InstallationID:      installation.ID,
				Account:             installation.Account.Login,
				AccountID:           installation.Account.ID,
			})
		}
	}

	for _, match := range matches {
		if !janitorActiveFor(r.janitor, match.RegistrationID) {
			return InstallationBinding{}, &uncoveredRegistrationError{janitorInactiveError(r.janitor, match.RegistrationID)}
		}
	}

	switch len(matches) {
	case 0:
		return InstallationBinding{}, fmt.Errorf("installation resolution: owner %q: %w", owner, ErrNoInstallation)
	case 1:
		return matches[0], nil
	default:
		return InstallationBinding{}, fmt.Errorf("installation resolution: owner %q matched multiple registrations: %w",
			owner, ErrAmbiguousInstallation)
	}
}

func janitorActiveFor(status JanitorStatus, registrationID int64) bool {
	if status == nil {
		return false
	}
	if awaiter, ok := status.(resolverJanitorAwaiter); ok {
		return awaiter.AwaitActiveFor(registrationID)
	}
	return status.ActiveFor(registrationID)
}

type uncoveredRegistrationError struct{ cause error }

func (e *uncoveredRegistrationError) Error() string { return e.cause.Error() }

func (e *uncoveredRegistrationError) Unwrap() error { return e.cause }

func refusedForMissingCoverage(err error) bool {
	var uncovered *uncoveredRegistrationError
	return errors.As(err, &uncovered)
}

func opaqueUnlessUncovered(err error, message string) error {
	if refusedForMissingCoverage(err) {
		return err
	}
	return errors.New(message)
}

func janitorInactiveError(status JanitorStatus, registrationIDs ...int64) error {
	requested := make(map[int64]struct{}, len(registrationIDs))
	for _, registrationID := range registrationIDs {
		requested[registrationID] = struct{}{}
	}
	causeByRegistration := make(map[int64]error, len(requested))
	if source, ok := status.(resolverJanitorFaultSource); ok {
		for _, fault := range source.RegistrationFaults() {
			if _, ok := requested[fault.RegistrationID]; !ok || fault.Err == nil {
				continue
			}
			causeByRegistration[fault.RegistrationID] = fmt.Errorf(
				"registration %d janitor fault: %w",
				fault.RegistrationID,
				fault.Err,
			)
		}
	}
	if source, ok := status.(resolverJanitorChurnSource); ok {
		for _, churn := range source.ChurningRegistrations() {
			if _, ok := requested[churn.RegistrationID]; !ok {
				continue
			}
			if _, hasCause := causeByRegistration[churn.RegistrationID]; hasCause {
				continue
			}
			causeByRegistration[churn.RegistrationID] = fmt.Errorf(
				"registration %d janitor removal churn for %d consecutive passes",
				churn.RegistrationID,
				churn.ConsecutivePasses,
			)
		}
	}
	if source, ok := status.(resolverJanitorIncompleteSource); ok {
		for _, incomplete := range source.IncompleteRegistrations() {
			if _, ok := requested[incomplete.RegistrationID]; !ok {
				continue
			}
			if _, hasCause := causeByRegistration[incomplete.RegistrationID]; hasCause {
				continue
			}
			causeByRegistration[incomplete.RegistrationID] = fmt.Errorf(
				"registration %d janitor reconciliation incomplete: removal budget",
				incomplete.RegistrationID,
			)
		}
	}
	if len(causeByRegistration) == len(requested) {
		causes := make([]error, 0, len(requested))
		seen := make(map[int64]struct{}, len(requested))
		for _, registrationID := range registrationIDs {
			if _, ok := seen[registrationID]; ok {
				continue
			}
			seen[registrationID] = struct{}{}
			causes = append(causes, causeByRegistration[registrationID])
		}
		return fmt.Errorf("installation resolution: %w", errors.Join(causes...))
	}
	return fmt.Errorf(
		"installation resolution: registration %d: %w",
		registrationIDs[0],
		ErrJanitorInactive,
	)
}

func (r *InstallationResolver) allowsRepository(
	registrationID, installationID, repositoryID int64,
) bool {
	if r == nil || r.janitor == nil {
		return false
	}
	if awaiter, ok := r.janitor.(resolverJanitorRepositoryAwaiter); ok {
		return awaiter.AwaitAllowsRepository(registrationID, installationID, repositoryID)
	}
	return r.janitor.AllowsRepository(registrationID, installationID, repositoryID)
}

func expectedInstallationOwner(app AppCredentials, requested string) string {
	if app.Visibility == AppVisibilityPrivate {
		return app.Owner
	}
	return requested
}

func (r *InstallationResolver) installations(ctx context.Context, app AppCredentials) ([]installationResponse, error) {
	jwt, err := AppJWT(app.Key, app.AppID, r.now())
	if err != nil {
		return nil, fmt.Errorf("installation resolution: registration %d: %w", app.AppID, err)
	}
	var all []installationResponse
	for page := 1; page <= installationMaxPages; page++ {
		pageInstallations, err := installationPage(
			ctx,
			r.client,
			r.baseURL,
			jwt,
			page,
			installationPageSize,
		)
		if err != nil {
			return nil, fmt.Errorf("installation resolution: %w", err)
		}
		all = append(all, pageInstallations...)
		if len(pageInstallations) < installationPageSize {
			return all, nil
		}
	}
	return nil, errors.New("installation resolution: installation pagination exceeded the safety limit")
}

func installationPage(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	jwt Secret,
	page int,
	pageSize int,
) ([]installationResponse, error) {
	path := "/app/installations?per_page=" + strconv.Itoa(pageSize) + "&page=" + strconv.Itoa(page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		drainAndClose(resp.Body)
		return nil, &APIError{
			Status:      resp.StatusCode,
			RequestPath: "/app/installations",
		}
	}
	var installations []installationResponse
	decodeErr := decodeResponse(resp.Body, &installations)
	drainAndClose(resp.Body)
	if decodeErr != nil || installations == nil {
		return nil, errors.New("decode response")
	}
	if len(installations) > pageSize {
		return nil, errors.New("response page exceeds the requested limit")
	}
	return installations, nil
}
