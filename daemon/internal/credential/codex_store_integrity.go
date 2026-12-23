package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func ObserveCodexStoreIntegrity(root, path string) (CodexStoreIntegrity, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return CodexStoreIntegrity{}, errors.New("auth-store path is not a clean absolute path")
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return CodexStoreIntegrity{}, fmt.Errorf("auth store %q: %w", path, runnerio.ErrCredentialStoreAbsent)
	}
	resolved, body, _, err := ReadPrivateFile(root, path, runnerio.MaxCodexAuthSnapshotBytes)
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
