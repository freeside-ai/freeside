package ward

import (
	"bytes"
	"context"
	"io"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type SetupTokenRead struct {
	Token       SetupToken
	TreeDigest  domain.Digest
	TokenDigest domain.Digest
}

func ReadSetupToken(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	authorize RuntimeResourceAuthorizer,
) (SetupTokenRead, error) {
	return ReadSetupTokenIn(ctx, runtime, exporterImage, volume, authorize, "")
}

func ReadSetupTokenIn(
	ctx context.Context,
	runtime Runtime,
	exporterImage, volume string,
	authorize RuntimeResourceAuthorizer,
	scratchParent string,
) (SetupTokenRead, error) {
	seen, token, err := observeSetupTokenStore(
		ctx, runtime, exporterImage, volume, authorize, credObserverTokenRead, scratchParent,
	)
	if err != nil {
		return SetupTokenRead{}, err
	}
	return SetupTokenRead{Token: token, TreeDigest: seen.TreeDigest, TokenDigest: seen.TokenDigest}, nil
}

func readCredTokenCopy(archive io.Reader, copyPath, tokenDigest string) (SetupToken, error) {
	raw, found, err := extractArchiveRegularFile(archive, copyPath, maxStoredSetupTokenBytes)
	if err != nil {
		return SetupToken{}, failw(CheckAuthStoreMutationLease, err, "read stored token from observer rootfs: %v", err)
	}
	if !found {
		return SetupToken{}, failf(CheckAuthStoreMutationLease, "credential observer produced no token copy")
	}
	if contentaddr.Hex(contentaddr.Sum(raw)) != tokenDigest {
		return SetupToken{}, failf(CheckAuthStoreMutationLease,
			"token copy does not match the token digest the proof attests")
	}
	token, err := NewSetupToken(bytes.TrimRight(raw, "\n"))
	if err != nil {
		return SetupToken{}, failw(CheckAuthStoreMutationLease, err, "stored credential is not a setup token: %v", err)
	}
	return token, nil
}
