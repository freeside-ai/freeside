package credential

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/reviewjournal"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

type AuthStoreLeaser interface {
	GetIdentity(ctx context.Context, id domain.AuthIdentityID) (domain.AuthIdentity, error)
	AuthStoreVolume(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID) (string, error)
	Acquire(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	Get(ctx context.Context, id domain.AuthIdentityID) (domain.AuthStoreMutationLease, error)
	Renew(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, now, expiresAt time.Time) (domain.AuthStoreMutationLease, error)
	Release(ctx context.Context, id domain.AuthIdentityID, holder domain.InvocationID,
		fence int64, releasedAt time.Time) error
}

type AuthStoreLeaseMutationGuard interface {
	WithHeldLeaseMutation(
		ctx context.Context, lease domain.AuthStoreMutationLease,
		now func() time.Time, mutation func() error,
	) error
}

type PrivateFileMetadata struct {
	Mode     os.FileMode
	UID, GID uint32
	Device   string
	Ino      uint64
}

func ReadPrivateFile(root, file string, limit int64) (string, []byte, PrivateFileMetadata, error) {
	rootInfo, err := os.Lstat(root) //nolint:gosec,nolintlint // G703: Lstat reads only metadata, and a root that is not a private directory owned by this user is refused below. nolintlint is exempt because gosec 2.29 reports G703 here on only some runs.
	var rootStat *syscall.Stat_t
	rootStatOK := false
	if rootInfo != nil {
		rootStat, rootStatOK = rootInfo.Sys().(*syscall.Stat_t)
	}
	rootOwned := rootStatOK && ownedByEUID(rootStat, os.Geteuid())
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode().Perm()&0o077 != 0 || !rootOwned {
		return "", nil, PrivateFileMetadata{}, errors.New("input root is not a private directory")
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, PrivateFileMetadata{}, errors.New("input root cannot be resolved")
	}
	info, err := os.Lstat(file) //nolint:gosec,nolintlint // G703: Lstat reads only metadata; the file is opened only after it resolves inside the private root. nolintlint is exempt because gosec 2.29 reports G703 here on only some runs.
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, PrivateFileMetadata{}, errors.New("input is not a regular file")
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", nil, PrivateFileMetadata{}, errors.New("input cannot be resolved")
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedFile)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", nil, PrivateFileMetadata{}, errors.New("input resolves outside the trusted root")
	}
	if !runnerio.CLISafe(resolvedFile) {
		return "", nil, PrivateFileMetadata{}, errors.New("input path is not CLI-safe")
	}
	//nolint:gosec,nolintlint // G703: resolvedFile is symlink-resolved, inside the private root, and CLI-safe; O_NOFOLLOW and the post-open identity checks refuse a swap. nolintlint is exempt because gosec 2.29 reports G703 here on only some runs.
	f, err := os.OpenFile(resolvedFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, PrivateFileMetadata{}, errors.New("input cannot be opened")
	}
	defer f.Close() //nolint:errcheck // read-only file
	openedInfo, err := f.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return "", nil, PrivateFileMetadata{}, errors.New("input changed while it was admitted")
	}
	stat, ok := openedInfo.Sys().(*syscall.Stat_t)
	if !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o077 != 0 ||
		openedInfo.Mode().Perm()&0o400 == 0 || !ok || stat.Nlink != 1 ||
		!ownedByEUID(stat, os.Geteuid()) {
		return "", nil, PrivateFileMetadata{}, errors.New("input is not a private, singly linked regular file")
	}
	body, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", nil, PrivateFileMetadata{}, errors.New("input cannot be read")
	}
	if int64(len(body)) > limit {
		return "", nil, PrivateFileMetadata{}, errors.New("input exceeds its byte limit")
	}
	metadata := PrivateFileMetadata{
		Mode: openedInfo.Mode().Perm(), UID: stat.Uid, GID: stat.Gid,
		Device: fmt.Sprint(stat.Dev), Ino: uint64(stat.Ino),
	}
	return resolvedFile, body, metadata, nil
}

func ownedByEUID(stat *syscall.Stat_t, euid int) bool {
	return stat != nil && euid >= 0 && uint64(stat.Uid) == uint64(euid)
}

func CodexAgentAuthSnapshot(mode runnerio.CodexAuthMode, body []byte) ([]byte, *time.Time, error) {
	auth, expires, err := runnerio.InspectCodexHostAuth(mode, body)
	if err != nil {
		return nil, nil, err
	}
	if mode != runnerio.CodexAuthSubscription || auth.Tokens == nil ||
		auth.Tokens.RefreshToken == nil || *auth.Tokens.RefreshToken == "" {
		return bytes.Clone(body), expires, nil
	}
	empty := ""
	auth.Tokens.RefreshToken = &empty
	snapshot, err := json.Marshal(auth)
	if err != nil {
		return nil, nil, errors.New("auth.json snapshot cannot be encoded")
	}
	return snapshot, expires, nil
}

func codexOperationalCheckf(check runnerio.Check, format string, args ...any) error {
	return fmt.Errorf("%w: %w", reviewjournal.ErrCodexReviewOperational, runnerio.Failf(check, format, args...))
}

func newRandomToken() (string, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return hex.EncodeToString(token[:]), nil
}

type CodexAuthConfig struct {
	InputRoot                   string
	AccessTokenLifetimeFloor    time.Duration
	AccessTokenRefreshThreshold time.Duration
	AuthStoreLeaser             AuthStoreLeaser
	AuthRefresher               CodexAuthRefresher
	AuthState                   CodexAuthState
	Now                         func() time.Time
	LeaseDuration               time.Duration
	ReleaseTimeout              time.Duration
}

type CodexAuthLaunch struct {
	WorkflowRunID  domain.RunID
	AuthMode       runnerio.CodexAuthMode
	AuthIdentityID domain.AuthIdentityID
	AuthSnapshot   string
}

func readPrivateFileBody(root, file string, limit int64) (string, []byte, error) {
	path, body, _, err := ReadPrivateFile(root, file, limit)
	return path, body, err
}

func InspectCodexAuthReadiness(
	inputRoot, snapshotPath string,
	mode runnerio.CodexAuthMode,
	identityID domain.AuthIdentityID,
	now time.Time,
	lifetimeFloor, refreshThreshold time.Duration,
	refreshOnDemand bool,
) (string, *time.Time, error) {
	resolvedPath, hostBody, err := readPrivateFileBody(inputRoot, snapshotPath, runnerio.MaxCodexAuthSnapshotBytes)
	if err != nil {
		return "", nil, err
	}
	if mode == runnerio.CodexAuthSubscription && identityID == "" {
		return resolvedPath, nil, errors.New("codex auth identity is empty")
	}
	hostAuth, hostExpiresAt, err := runnerio.InspectCodexHostAuth(mode, hostBody)
	if err != nil {
		return "", nil, err
	}
	agentBody, _, err := CodexAgentAuthSnapshot(mode, hostBody)
	if err != nil {
		return "", nil, err
	}
	expiresAt, err := runnerio.InspectCodexAuthSnapshot(mode, agentBody)
	if err != nil {
		return "", nil, err
	}
	if mode == runnerio.CodexAuthSubscription &&
		(expiresAt == nil || expiresAt.Sub(now.UTC()) < lifetimeFloor) {
		return resolvedPath, expiresAt, errors.New("codex access token does not meet the configured lifetime floor")
	}
	if mode == runnerio.CodexAuthSubscription && refreshOnDemand &&
		(hostExpiresAt == nil || hostExpiresAt.Sub(now.UTC()) < refreshThreshold) {
		if hostAuth.Tokens == nil || hostAuth.Tokens.RefreshToken == nil ||
			*hostAuth.Tokens.RefreshToken == "" {
			return resolvedPath, expiresAt, errors.New("codex host auth store carries no refresh token below the refresh threshold")
		}
	}
	return resolvedPath, expiresAt, nil
}
