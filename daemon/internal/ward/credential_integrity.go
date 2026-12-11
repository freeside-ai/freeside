package ward

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

var ErrCredentialStoreAbsent = errors.New("credential store is absent")

type SetupTokenIntegrity struct {
	TreeDigest  domain.Digest
	TokenDigest domain.Digest
	Truncated   bool
}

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

type CodexStoreIntegrity struct {
	ContentDigest domain.Digest
	Truncated     bool
}

func ObserveCodexStoreIntegrity(root, path string) (CodexStoreIntegrity, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return CodexStoreIntegrity{}, errors.New("auth-store path is not a clean absolute path")
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return CodexStoreIntegrity{}, fmt.Errorf("auth store %q: %w", path, ErrCredentialStoreAbsent)
	}
	resolved, body, err := readCodexReviewInput(root, path, maxCodexAuthSnapshotBytes)
	if err != nil {
		return CodexStoreIntegrity{}, fmt.Errorf("read auth store: %w", err)
	}
	if resolved != path {
		return CodexStoreIntegrity{}, errors.New("auth-store path does not resolve to itself")
	}
	return CodexStoreIntegrity{
		ContentDigest: domain.Digest(contentaddr.Sum(body)),
		Truncated:     jsonDocumentTruncated(body),
	}, nil
}

func jsonDocumentTruncated(body []byte) bool {
	var document json.RawMessage
	err := strictjson.DecodeAllowingUnknownFields(
		body, &document, strictjson.TolerateInvalidUTF8, strictjson.NoLimit)
	if errors.Is(err, strictjson.ErrTrailingData) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
