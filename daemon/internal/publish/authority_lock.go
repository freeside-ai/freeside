package publish

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const authorityWriterLockFileName = "app-authority-writer.lock"

var ErrAuthorityWriterLockHeld = errors.New("app authority writer lock is held by another holder")

var errAuthorityWriterLockUnusable = errors.New("unusable app authority writer lock")

type AuthorityWriterLock struct {
	dir string

	mu   sync.Mutex
	file *os.File
}

func AcquireAuthorityWriterLock(stateDir string) (*AuthorityWriterLock, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("app authority writer lock: empty state directory")
	}
	resolved, err := resolveExisting(stateDir)
	if err != nil {
		return nil, fmt.Errorf("app authority writer lock: %w", err)
	}
	info, err := os.Lstat(resolved) //nolint:gosec // G703: the caller's own state directory, resolved
	if err != nil {
		return nil, fmt.Errorf("app authority writer lock: state directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("app authority writer lock: %s is not a directory", resolved)
	}
	path := filepath.Join(resolved, authorityWriterLockFileName)
	if err := rejectSymlinkedPath(path); err != nil {
		return nil, fmt.Errorf("app authority writer lock: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G304: fixed name under the resolved state directory
	if err != nil {
		return nil, fmt.Errorf("app authority writer lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrAuthorityWriterLockHeld, path)
		}
		return nil, fmt.Errorf("app authority writer lock: %w", err)
	}
	return &AuthorityWriterLock{dir: resolved, file: f}, nil
}

func (l *AuthorityWriterLock) Dir() string { return l.dir }

func (l *AuthorityWriterLock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	if unlockErr != nil {
		unlockErr = fmt.Errorf("app authority writer lock: unlock: %w", unlockErr)
	}
	err := errors.Join(unlockErr, l.file.Close())
	l.file = nil
	return err
}

func (l *AuthorityWriterLock) Covers(stateDir string) error {
	dir, err := l.requireHeld()
	if err != nil {
		return err
	}
	resolved, err := resolveExisting(stateDir)
	if err != nil {
		return fmt.Errorf("app authority writer lock: %w", err)
	}
	if resolved != dir {
		return fmt.Errorf("%w: held on %s, not %s", errAuthorityWriterLockUnusable, dir, resolved)
	}
	return nil
}

func (l *AuthorityWriterLock) requireHeld() (string, error) {
	if l == nil {
		return "", fmt.Errorf("%w: nil lock", errAuthorityWriterLockUnusable)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return "", fmt.Errorf("%w: released", errAuthorityWriterLockUnusable)
	}
	return l.dir, nil
}
