package ward

import (
	"context"
	"errors"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func ObserveSetupTokenVolume(
	runtime Runtime, exporterImage string, authorize RuntimeResourceAuthorizer,
) func(context.Context, string) (domain.Digest, error) {
	return func(ctx context.Context, volume string) (domain.Digest, error) {
		if !digestPinnedImagePattern.MatchString(exporterImage) {
			return "", errors.New("exporter image is not digest-pinned")
		}
		hexDigest, err := observeCredentialVolume(
			ctx, runtime, exporterImage, volume, CredentialManifestSetupToken, authorize,
		)
		if err != nil {
			return "", err
		}
		digest, ok := contentaddr.FromHex(hexDigest)
		if !ok {
			return "", errors.New("credential volume proof carries no tree digest")
		}
		return domain.Digest(digest), nil
	}
}
