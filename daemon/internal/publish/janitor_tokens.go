package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	janitorMintStrikeLimit  = 3
	janitorMintTimeout      = 30 * time.Second
	janitorRevokeTimeout    = 10 * time.Second
	janitorTokenReplaceLead = 5 * time.Minute
)

type grantReadToken struct {
	value          Secret
	installationID int64
	requestedAt    time.Time
	heldUntil      time.Time
	reuseUntil     time.Time
	spent          bool
	revokeErr      error
}

func (t *grantReadToken) reusable(now time.Time) bool { return !t.spent && now.Before(t.reuseUntil) }

func (j *InstallationJanitor) enumerateRepositoryGrants(
	ctx context.Context,
	jwt Secret,
	registrationID int64,
	installationID int64,
) ([]int64, error) {
	if token := j.reusableToken(installationID); token != nil {
		repositoryIDs, err := j.listInstallationRepositories(ctx, token.value)
		if err == nil {
			return repositoryIDs, nil
		}
		if !tokenNotAccepted(err) {
			return nil, j.giveUpToken(ctx, token, err)
		}
		if err := storeFailure(j.revokeHeldTokens(ctx, token)); err != nil {
			return nil, err
		}
	}
	token, err := j.mintHeldGrantReadToken(ctx, jwt, registrationID, installationID)
	if err != nil {
		return nil, err
	}
	repositoryIDs, err := j.listInstallationRepositories(ctx, token.value)
	if err != nil {
		return nil, j.giveUpToken(ctx, token, err)
	}
	return repositoryIDs, nil
}

func (j *InstallationJanitor) giveUpToken(ctx context.Context, token *grantReadToken, cause error) error {
	if ctx.Err() != nil {
		return cause
	}
	return errors.Join(cause, j.revokeHeldTokens(ctx, token))
}

func tokenNotAccepted(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized
}

func wallClock(t time.Time) time.Time { return t.Round(0) }

func storeFailure(err error) error {
	var unproven *janitorCredentialError
	if errors.As(err, &unproven) {
		return nil
	}
	return err
}

func (j *InstallationJanitor) mintHeldGrantReadToken(
	ctx context.Context,
	jwt Secret,
	registrationID int64,
	installationID int64,
) (*grantReadToken, error) {
	requestedAt := wallClock(j.now().UTC())
	strike := InstallationMintStrike{
		InstallationID: installationID,
		RegistrationID: registrationID,
		RequestedAt:    requestedAt,
		HeldUntil:      requestedAt.Add(installationTokenLifetime + installationTokenSkew),
	}
	if err := j.strikes.RecordInstallationMintStrike(strike, janitorMintStrikeLimit); err != nil {
		if errors.Is(err, ErrJanitorMintHeld) {
			return nil, err
		}
		return nil, fmt.Errorf("mint grant-read token: %w: %w", errJanitorUnsafe, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, j.releaseMintStrike(installationID, requestedAt))
	}
	mintCtx, cancelMint := context.WithTimeout(context.WithoutCancel(ctx), janitorMintTimeout)
	value, expiresAt, mintErr := j.mintGrantReadToken(mintCtx, jwt, registrationID, installationID)
	cancelMint()
	if value.Reveal() == "" {
		if errors.Is(mintErr, errJanitorUnsafe) {
			return nil, mintErr
		}
		return nil, errors.Join(mintErr, j.releaseMintStrike(installationID, requestedAt))
	}
	token := &grantReadToken{
		value:          value,
		installationID: installationID,
		requestedAt:    requestedAt,
		heldUntil:      strike.HeldUntil,
		reuseUntil:     expiresAt.Add(-janitorTokenReplaceLead),
	}
	j.holdToken(token)
	if mintErr != nil {
		return nil, j.giveUpToken(ctx, token, mintErr)
	}
	return token, nil
}

func (j *InstallationJanitor) replaceUnusableTokens(ctx context.Context) error {
	if err := j.settleExpiredTokens(); err != nil {
		return err
	}
	now := j.now()
	unusable := slices.DeleteFunc(j.heldTokens(), func(token *grantReadToken) bool { return token.reusable(now) })
	return storeFailure(j.revokeHeldTokens(ctx, unusable...))
}

func (j *InstallationJanitor) settleExpiredTokens() error {
	now := j.now()
	for _, token := range j.heldTokens() {
		if now.Before(token.heldUntil) {
			continue
		}
		if err := j.settleToken(token); err != nil {
			return err
		}
	}
	return nil
}

func (j *InstallationJanitor) revokeHeldTokens(ctx context.Context, tokens ...*grantReadToken) error {
	if len(tokens) == 0 {
		return nil
	}
	j.spendTokens(tokens)
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), janitorRevokeTimeout)
	defer cancel()
	outcomes := make([]error, len(tokens))
	var revokes sync.WaitGroup
	for i, token := range tokens {
		revokes.Go(func() { outcomes[i] = j.revokeInstallationToken(revokeCtx, token.value) })
	}
	revokes.Wait()
	var unproven, unsafe []error
	for i, token := range tokens {
		if outcomes[i] != nil {
			unproven = append(unproven, outcomes[i])
			j.recordFailedRevoke(token, outcomes[i])
			continue
		}
		if err := j.settleToken(token); err != nil {
			unsafe = append(unsafe, err)
		}
	}
	if len(unsafe) > 0 {
		return errors.Join(append(unsafe, unproven...)...)
	}
	if len(unproven) > 0 {
		return &janitorCredentialError{cause: errors.Join(unproven...)}
	}
	return nil
}

func (j *InstallationJanitor) holdToken(token *grantReadToken) {
	j.mu.Lock()
	j.held = append(j.held, token)
	j.mu.Unlock()
}

func (j *InstallationJanitor) heldTokens() []*grantReadToken {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return slices.Clone(j.held)
}

func (j *InstallationJanitor) installationTokens(installationID int64) []*grantReadToken {
	return slices.DeleteFunc(j.heldTokens(), func(token *grantReadToken) bool {
		return token.installationID != installationID
	})
}

func (j *InstallationJanitor) reusableToken(installationID int64) *grantReadToken {
	now := j.now()
	j.mu.RLock()
	defer j.mu.RUnlock()
	for _, token := range j.held {
		if token.installationID == installationID && token.reusable(now) {
			return token
		}
	}
	return nil
}

func (j *InstallationJanitor) UnrevokedTokens() error {
	if j == nil {
		return nil
	}
	j.mu.RLock()
	defer j.mu.RUnlock()
	var failed []error
	for _, token := range j.held {
		if token.revokeErr != nil {
			failed = append(failed, fmt.Errorf("installation %d: %w", token.installationID, token.revokeErr))
		}
	}
	return errors.Join(failed...)
}

func (j *InstallationJanitor) spendTokens(tokens []*grantReadToken) {
	j.mu.Lock()
	for _, token := range tokens {
		token.spent = true
	}
	j.mu.Unlock()
}

func (j *InstallationJanitor) recordFailedRevoke(token *grantReadToken, err error) {
	if tokenNotAccepted(err) {
		j.forgetToken(token)
		return
	}
	j.mu.Lock()
	token.revokeErr = err
	j.mu.Unlock()
}

func (j *InstallationJanitor) forgetToken(token *grantReadToken) {
	j.mu.Lock()
	j.held = slices.DeleteFunc(j.held, func(held *grantReadToken) bool { return held == token })
	j.mu.Unlock()
}

func (j *InstallationJanitor) settleToken(token *grantReadToken) error {
	j.forgetToken(token)
	return j.releaseMintStrike(token.installationID, token.requestedAt)
}

func (j *InstallationJanitor) releaseMintStrike(installationID int64, requestedAt time.Time) error {
	if err := j.strikes.ReleaseInstallationMintStrike(installationID, requestedAt); err != nil {
		return fmt.Errorf("release mint strike: %w: %w", errJanitorUnsafe, err)
	}
	return nil
}
