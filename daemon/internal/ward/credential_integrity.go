package ward

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func ObserveSetupTokenIntegrity(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	authorize RuntimeResourceAuthorizer,
) (SetupTokenIntegrity, error) {
	return ObserveSetupTokenIntegrityIn(ctx, runtime, exporterImage, volume, authorize, "")
}

func ObserveSetupTokenIntegrityIn(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	authorize RuntimeResourceAuthorizer,
	scratchParent string,
) (SetupTokenIntegrity, error) {
	seen, _, err := observeSetupTokenStore(
		ctx, runtime, exporterImage, volume, authorize, credObserverIntegrity, scratchParent,
	)
	return seen, err
}

func observeSetupTokenStore(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	authorize RuntimeResourceAuthorizer,
	observer credObserver,
	scratchParent string,
) (SetupTokenIntegrity, SetupToken, error) {
	fail := func(err error) (SetupTokenIntegrity, SetupToken, error) {
		return SetupTokenIntegrity{}, SetupToken{}, err
	}
	if runtime == nil || volume == "" {
		return fail(errors.New("setup-token integrity observation requires a runtime and a volume"))
	}
	if !digestPinnedImagePattern.MatchString(exporterImage) {
		return fail(errors.New("exporter image is not digest-pinned"))
	}
	volumes, err := runtime.ListVolumes(ctx)
	if err != nil {
		return fail(fmt.Errorf("list volumes: %w", err))
	}
	present := false
	for _, v := range volumes {
		if v.Name == volume {
			present = true
			break
		}
	}
	if !present {
		return fail(fmt.Errorf("credential volume %q: %w", volume, ErrCredentialStoreAbsent))
	}
	proof, stored, err := observeCredentialVolumeProof(
		ctx, runtime, exporterImage, volume, CredentialManifestOpaque, authorize, observer, scratchParent,
	)
	if err != nil {
		return fail(err)
	}
	if proof.tokenDigest == "" {
		return fail(fmt.Errorf(
			"credential volume %q holds no token file: %w", volume, ErrCredentialStoreAbsent))
	}
	tree, treeOK := contentaddr.FromHex(proof.tree)
	token, tokenOK := contentaddr.FromHex(proof.tokenDigest)
	if !treeOK || !tokenOK {
		return fail(errors.New("credential volume proof carries a malformed digest"))
	}
	return SetupTokenIntegrity{
		TreeDigest:  domain.Digest(tree),
		TokenDigest: domain.Digest(token),
		Truncated:   !proof.tokenLengthOK,
	}, stored, nil
}
