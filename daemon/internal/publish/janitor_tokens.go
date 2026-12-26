package publish

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

const (
	janitorMintStrikeLimit = 3
	janitorMintTimeout     = 30 * time.Second
	janitorRevokeTimeout   = 10 * time.Second
)

type grantReadToken struct {
	value          Secret
	installationID int64
	requestedAt    time.Time
	heldUntil      time.Time
}

func (j *InstallationJanitor) enumerateRepositoryGrants(
	ctx context.Context,
	jwt Secret,
	registrationID int64,
	installationID int64,
) ([]int64, error) {
	token, err := j.mintHeldGrantReadToken(ctx, jwt, registrationID, installationID)
	if err != nil {
		return nil, err
	}
	repositoryIDs, listErr := j.listInstallationRepositories(ctx, token.value)
	if err := errors.Join(listErr, j.revokeHeldTokens(ctx, token)); err != nil {
		return nil, err
	}
	return repositoryIDs, nil
}

func (j *InstallationJanitor) mintHeldGrantReadToken(
	ctx context.Context,
	jwt Secret,
	registrationID int64,
	installationID int64,
) (*grantReadToken, error) {
	requestedAt := j.now().UTC()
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
	value, mintErr := j.mintGrantReadToken(mintCtx, jwt, registrationID, installationID)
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
	}
	j.holdToken(token)
	if mintErr != nil {
		return nil, errors.Join(mintErr, j.revokeHeldTokens(ctx, token))
	}
	return token, nil
}

func (j *InstallationJanitor) retryFailedRevokes(ctx context.Context) error {
	now := j.now()
	var retry []*grantReadToken
	for _, token := range j.heldTokens() {
		if now.Before(token.heldUntil) {
			retry = append(retry, token)
			continue
		}
		if err := j.settleToken(token); err != nil {
			return err
		}
	}
	err := j.revokeHeldTokens(ctx, retry...)
	var unproven *janitorCredentialError
	if errors.As(err, &unproven) {
		return nil
	}
	return err
}

func (j *InstallationJanitor) revokeHeldTokens(ctx context.Context, tokens ...*grantReadToken) error {
	if len(tokens) == 0 {
		return nil
	}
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

func (j *InstallationJanitor) settleToken(token *grantReadToken) error {
	j.mu.Lock()
	j.held = slices.DeleteFunc(j.held, func(held *grantReadToken) bool { return held == token })
	j.mu.Unlock()
	return j.releaseMintStrike(token.installationID, token.requestedAt)
}

func (j *InstallationJanitor) releaseMintStrike(installationID int64, requestedAt time.Time) error {
	if err := j.strikes.ReleaseInstallationMintStrike(installationID, requestedAt); err != nil {
		return fmt.Errorf("release mint strike: %w: %w", errJanitorUnsafe, err)
	}
	return nil
}
