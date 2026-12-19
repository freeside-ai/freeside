package credential

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type CodexUsageCollector struct {
	Store     *store.Store
	InputRoot string
	Read      func(context.Context, runnerio.CodexAccessSnapshot, runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error)
}

var errUsageCredential = errors.New("cannot verify the Codex enrollment. Check its sign-in and credential store, then retry")

func (c CodexUsageCollector) CollectUsage(ctx context.Context, req runnerio.UsageCollectionRequest) (runnerio.UsageCollection, error) {
	var empty runnerio.UsageCollection
	if c.Read == nil {
		return runnerio.UsageCollection{
			Availability: domain.AvailabilityUnsupported,
			Detail:       "Codex usage needs a pinned host Codex CLI, a credential input root, and macOS sandbox support.",
		}, nil
	}
	if req.Enrollment.HarnessClient != domain.HarnessClientCodexCLI || req.Enrollment.AuthMethod != domain.AuthMethodOAuth {
		return runnerio.UsageCollection{Availability: domain.AvailabilityUnsupported, Detail: "Codex usage needs a subscription signed in with OAuth."}, nil
	}
	var result runnerio.UsageCollection
	err := holdCodexGeneration(ctx, c.Store, req.Enrollment.ID, req.Generation,
		func(e domain.ClientEnrollment) bool { return e == req.Enrollment },
		func(ctx context.Context, gen domain.EnrollmentGeneration, held func() bool) error {
			if gen.StoreManifestDigest == nil {
				return errUsageCredential
			}
			snapshot, err := codexStoredSnapshot(c.InputRoot, gen, gen.StoreManifestDigest)
			if errors.Is(err, ErrCredentialReadDigestMismatch) {
				return errors.New("the Codex store changed since enrollment. Check for rotation and verify a matching enrollment generation before retrying")
			}
			if err != nil || !held() {
				return errUsageCredential
			}
			result, err = c.Read(ctx, snapshot, req)
			return err
		})
	if errors.Is(err, errUsageCredential) {
		return empty, err
	}
	return result, err
}

func codexStoredSnapshot(
	root string, gen domain.EnrollmentGeneration, recorded *domain.Digest,
) (runnerio.CodexAccessSnapshot, error) {
	var empty runnerio.CodexAccessSnapshot
	path := gen.AuthStoreVolume
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return empty, errUsageCredential
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		return empty, errUsageCredential
	}
	resolved := filepath.Join(parent, filepath.Base(root))
	rel, err := filepath.Rel(resolved, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return empty, errUsageCredential
	}
	file, err := openUsageStore(resolved, rel)
	if err != nil {
		return empty, errUsageCredential
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 ||
		info.Size() < 1 || info.Size() > runnerio.MaxCodexAuthSnapshotBytes {
		return empty, errUsageCredential
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || stat.Nlink != 1 {
		return empty, errUsageCredential
	}
	body, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(body)) != info.Size() {
		return empty, errUsageCredential
	}
	if recorded != nil && domain.Digest(contentaddr.Sum(body)) != *recorded {
		return empty, ErrCredentialReadDigestMismatch
	}
	auth, _, err := runnerio.InspectCodexHostAuth(runnerio.CodexAuthSubscription, body)
	if err != nil || auth.Tokens.AccountID == nil || *auth.Tokens.AccountID != gen.AccountBinding {
		return empty, errUsageCredential
	}
	parts := strings.Split(auth.Tokens.AccessToken, ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err != nil || parts[0] == "" || parts[2] == "" || strictjson.DecodeAllowingUnknownFields(payload, &claims, strictjson.RejectInvalidUTF8, runnerio.MaxCodexAuthSnapshotBytes) != nil ||
		claims.Exp <= time.Now().Unix() || claims.Exp > 253402300799 {
		return empty, errUsageCredential
	}
	safe, err := json.Marshal(runnerio.CodexAuthFile{AuthMode: "chatgpt", Tokens: &runnerio.CodexAuthTokens{
		IDToken: auth.Tokens.IDToken, AccessToken: auth.Tokens.AccessToken, AccountID: auth.Tokens.AccountID, RefreshToken: new(""),
	}})
	if err != nil {
		return empty, errUsageCredential
	}
	return runnerio.NewCodexAccessSnapshot(safe)
}

func openUsageStore(root, rel string) (*os.File, error) {
	fd, err := unix.Open(root, unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || int(stat.Uid) != os.Geteuid() || stat.Mode&0o077 != 0 {
		_ = unix.Close(fd)
		return nil, errUsageCredential
	}
	parts := strings.Split(rel, "/")
	for i, name := range parts {
		flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, name, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), rel), nil
}
