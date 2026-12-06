package publish

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
)

const (
	installationAuthorityFileName = "installation-authority.json"

	installationJanitorJournalFileName = "installation-janitor-journal.json"

	installationJanitorArchiveFileName = "installation-janitor-journal.archive.json"

	installationJanitorLockFileName = "installation-janitor-journal.lock"

	installationAuthorityMaxBytes = 1 << 20

	installationJournalMaxBytes = 8 << 20
)

type InstallationAuthorityStore struct {
	dir string
	mu  sync.Mutex
}

var (
	_ InstallationAuthoritySource = (*InstallationAuthorityStore)(nil)
	_ JanitorRecorder             = (*InstallationAuthorityStore)(nil)
)

func NewInstallationAuthorityStore(lock *AuthorityWriterLock) (*InstallationAuthorityStore, error) {
	resolved, err := lock.requireHeld()
	if err != nil {
		return nil, fmt.Errorf("installation authority: %w", err)
	}
	if err := rejectNonDir(resolved); err != nil {
		return nil, fmt.Errorf("installation authority: %w", err)
	}
	return &InstallationAuthorityStore{dir: resolved}, nil
}

func (s *InstallationAuthorityStore) InitializeDocument(ctx context.Context) error {
	if s == nil {
		return errors.New("installation authority: nil store")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockJournal()
	if err != nil {
		return err
	}
	defer unlock()

	path := filepath.Join(s.dir, installationAuthorityFileName)
	payload, err := (InstallationAuthorityDocument{
		Version:       installationAuthoritySnapshotVersion,
		Registrations: []InstallationAuthorityEntry{},
	}).Encode()
	if err != nil {
		return err
	}
	if err := writeFileExclSync(path, payload); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("installation authority: initialize: %w", err)
	}
	existing, err := s.readFile(installationAuthorityFileName, installationAuthorityMaxBytes)
	if err != nil {
		return fmt.Errorf(
			"installation authority: %w: %w", err, ErrInstallationAuthoritySnapshot)
	}
	_, err = DecodeInstallationAuthorityDocument(existing)
	return err
}

func (s *InstallationAuthorityStore) InitializeRegistration(
	ctx context.Context,
	registration AppRegistration,
) error {
	if err := registration.validate(); err != nil {
		return fmt.Errorf("installation authority: initialize registration: %w", err)
	}
	return s.UpdateDocument(ctx, func(document *InstallationAuthorityDocument) error {
		for _, entry := range document.Registrations {
			if entry.RegistrationID != registration.AppID {
				continue
			}
			for _, owner := range entry.TrustedOwners {
				if owner.ID == registration.OwnerID &&
					strings.EqualFold(owner.Login, registration.Owner) {
					return nil
				}
			}
			return fmt.Errorf(
				"installation authority: registration %d already has different owner authority",
				registration.AppID,
			)
		}
		document.Registrations = append(document.Registrations, InstallationAuthorityEntry{
			RegistrationID:        registration.AppID,
			ActiveEpoch:           1,
			DurableIntentRevision: 1,
			TrustedOwners: []TrustedOwnerRecord{{
				Login: registration.Owner,
				ID:    registration.OwnerID,
			}},
			TrustedInstallations: []TrustedInstallationRecord{},
			Pending:              nil,
		})
		slices.SortFunc(document.Registrations, func(a, b InstallationAuthorityEntry) int {
			return cmp.Compare(a.RegistrationID, b.RegistrationID)
		})
		return nil
	})
}

func (s *InstallationAuthorityStore) InstallationAuthority(
	ctx context.Context,
	registrationID int64,
) (InstallationAuthority, error) {
	if s == nil {
		return InstallationAuthority{}, errors.New("installation authority: nil store")
	}
	if err := ctx.Err(); err != nil {
		return InstallationAuthority{}, err
	}
	if registrationID <= 0 {
		return InstallationAuthority{}, fmt.Errorf(
			"installation authority: registration id %d is not positive: %w",
			registrationID, ErrInstallationAuthoritySnapshot,
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	payload, err := s.readFile(installationAuthorityFileName, installationAuthorityMaxBytes)
	if err != nil {
		return InstallationAuthority{}, fmt.Errorf(
			"installation authority: %w: %w", err, ErrInstallationAuthoritySnapshot,
		)
	}
	document, err := DecodeInstallationAuthorityDocument(payload)
	if err != nil {
		return InstallationAuthority{}, err
	}
	journal, err := s.loadJournalLocked()
	if err != nil {
		return InstallationAuthority{}, err
	}
	entry, err := document.entry(registrationID)
	if err != nil {
		return InstallationAuthority{}, err
	}
	served, err := applyQuarantine(entry, journal.Quarantined)
	if err != nil {
		return InstallationAuthority{}, err
	}
	snapshot := served.authority()
	for _, record := range journal.Quarantined {
		if record.RegistrationID == registrationID {
			snapshot.QuarantinedInstallationIDs = append(snapshot.QuarantinedInstallationIDs, record.InstallationID)
		}
	}
	return snapshot, nil
}

func (s *InstallationAuthorityStore) Document(
	ctx context.Context,
) (InstallationAuthorityDocument, error) {
	if s == nil {
		return InstallationAuthorityDocument{}, errors.New("installation authority: nil store")
	}
	if err := ctx.Err(); err != nil {
		return InstallationAuthorityDocument{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, err := s.readFile(installationAuthorityFileName, installationAuthorityMaxBytes)
	if err != nil {
		return InstallationAuthorityDocument{}, fmt.Errorf(
			"installation authority: %w: %w", err, ErrInstallationAuthoritySnapshot)
	}
	return DecodeInstallationAuthorityDocument(payload)
}

func (s *InstallationAuthorityStore) UpdateDocument(
	ctx context.Context,
	update func(*InstallationAuthorityDocument) error,
) error {
	return s.updateDocument(ctx, update, nil)
}

func (s *InstallationAuthorityStore) UpdateQuarantinedInstallation(
	ctx context.Context, registrationID, installationID int64,
	update func(*InstallationAuthorityDocument) error,
) error {
	if registrationID <= 0 || installationID <= 0 {
		return errors.New("installation recovery: positive registration and quarantined installation IDs are required")
	}
	return s.updateDocument(ctx, update, &quarantineKey{registrationID: registrationID, installationID: installationID})
}

func (s *InstallationAuthorityStore) updateDocument(
	ctx context.Context, update func(*InstallationAuthorityDocument) error, recovery *quarantineKey,
) error {
	if s == nil {
		return errors.New("installation authority: nil store")
	}
	if update == nil {
		return errors.New("installation authority: nil document update")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockJournal()
	if err != nil {
		return err
	}
	defer unlock()
	payload, err := s.readFile(installationAuthorityFileName, installationAuthorityMaxBytes)
	if err != nil {
		return fmt.Errorf(
			"installation authority: %w: %w", err, ErrInstallationAuthoritySnapshot)
	}
	document, err := DecodeInstallationAuthorityDocument(payload)
	if err != nil {
		return err
	}
	var archive string
	if recovery != nil {
		journal, err := s.loadJournalLocked()
		if err != nil {
			return err
		}
		quarantined := false
		for _, record := range journal.Quarantined {
			if record.RegistrationID == recovery.registrationID && record.InstallationID == recovery.installationID {
				quarantined = true
			}
		}
		if !quarantined {
			return errors.New("installation recovery: selected installation is not quarantined")
		}
		entry, err := document.entry(recovery.registrationID)
		if err != nil {
			return err
		}
		archive = fmt.Sprintf("installation-recovery-%d-%d-%d.json", recovery.registrationID, recovery.installationID, entry.DurableIntentRevision)
	}
	if err := update(&document); err != nil {
		return err
	}
	replacement, err := document.Encode()
	if err != nil {
		return err
	}
	if archive != "" {
		previous, err := s.readFile(archive, installationAuthorityMaxBytes)
		if err == nil {
			if string(previous) != string(payload) {
				return errors.New("installation recovery: retained authority differs from current authority")
			}
		} else if errors.Is(err, os.ErrNotExist) {
			if err := s.writeFile(archive, payload); err != nil {
				return fmt.Errorf("retain installation authority before recovery: %w", err)
			}
		} else {
			return err
		}
	}
	return s.writeFile(installationAuthorityFileName, replacement)
}

func (s *InstallationAuthorityStore) RecordInstallationRemoval(record InstallationRemovalRecord) error {
	return s.record(janitorActionRemoval, record)
}

func (s *InstallationAuthorityStore) RecordInstallationQuarantine(record InstallationRemovalRecord) error {
	return s.record(janitorActionQuarantine, record)
}

func (s *InstallationAuthorityStore) record(action janitorAction, record InstallationRemovalRecord) error {
	if s == nil {
		return errors.New("installation janitor journal: nil store")
	}
	entry := janitorAuditEntry{
		Action:                action,
		RequestedAt:           record.RequestedAt.UTC(),
		RegistrationID:        record.RegistrationID,
		InstallationID:        record.InstallationID,
		AccountID:             record.AccountID,
		Reason:                record.Reason,
		ObservedRepositoryIDs: slices.Clone(record.ObservedRepositoryIDs),
	}
	if err := entry.validate(); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := s.lockJournal()
	if err != nil {
		return err
	}
	defer unlock()

	journal, err := s.loadJournalLocked()
	if err != nil {
		return err
	}
	updated := journal.record(entry)
	payload, err := updated.encode()
	if err != nil {
		return err
	}
	if len(payload) <= installationJournalMaxBytes {
		return s.writeFile(installationJanitorJournalFileName, payload)
	}
	live, archive, ok, err := updated.rotate(installationJournalMaxBytes/2, installationJournalMaxBytes)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf(
			"installation janitor journal: recording installation %d would grow the journal past "+
				"the %d byte limit even with every earlier audit entry archived",
			entry.InstallationID, installationJournalMaxBytes,
		)
	}
	if err := s.writeFile(installationJanitorArchiveFileName, archive); err != nil {
		return fmt.Errorf("installation janitor journal: archive: %w", err)
	}
	return s.writeFile(installationJanitorJournalFileName, live)
}

func (s *InstallationAuthorityStore) InstallationRemovals(
	ctx context.Context,
	registrationID int64,
) ([]InstallationRemovalRecord, error) {
	if s == nil {
		return nil, errors.New("installation janitor journal: nil store")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	journal, err := s.loadJournalLocked()
	if err != nil {
		return nil, err
	}
	var removals []InstallationRemovalRecord
	for _, entry := range journal.Entries {
		if entry.RegistrationID != registrationID {
			continue
		}
		removals = append(removals, InstallationRemovalRecord{
			RequestedAt:           entry.RequestedAt,
			RegistrationID:        entry.RegistrationID,
			InstallationID:        entry.InstallationID,
			AccountID:             entry.AccountID,
			Reason:                entry.Reason,
			ObservedRepositoryIDs: slices.Clone(entry.ObservedRepositoryIDs),
		})
	}
	return removals, nil
}

func (s *InstallationAuthorityStore) JournalPath() string {
	return filepath.Join(s.dir, installationJanitorJournalFileName)
}

func (s *InstallationAuthorityStore) lockJournal() (func(), error) {
	if err := s.assertDirectory(); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir, installationJanitorLockFileName)
	if err := rejectSymlinkedPath(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G304: fixed name under the resolved state directory
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

func (s *InstallationAuthorityStore) loadJournalLocked() (janitorJournal, error) {
	payload, err := s.readFile(installationJanitorJournalFileName, installationJournalMaxBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return janitorJournal{Version: installationJanitorJournalVersion}, nil
	}
	if err != nil {
		return janitorJournal{}, fmt.Errorf("installation janitor journal: %w", err)
	}
	return decodeJanitorJournal(payload)
}

func (s *InstallationAuthorityStore) readFile(name string, maxBytes int64) ([]byte, error) {
	if err := s.assertDirectory(); err != nil {
		return nil, err
	}
	path := filepath.Join(s.dir, name)
	if err := rejectSymlinkedPath(path); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: hardened open of a state path derived from the resolved state directory; the descriptor's kind and mode are verified below
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only descriptor; the read result is the outcome
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (mode %s)", path, info.Mode().Type())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is mode %04o, which is not owner-only", path, info.Mode().Perm())
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%s is %d bytes, over the %d byte limit", path, info.Size(), maxBytes)
	}
	payload, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > maxBytes {
		return nil, fmt.Errorf("%s grew past the %d byte limit while being read", path, maxBytes)
	}
	return payload, nil
}

func (s *InstallationAuthorityStore) writeFile(name string, payload []byte) (err error) {
	if err := s.assertDirectory(); err != nil {
		return err
	}
	for _, pattern := range []string{name + ".tmp-*", "." + name + "-*.tmp"} {
		stale, _ := filepath.Glob(filepath.Join(s.dir, pattern))
		for _, path := range stale {
			_ = os.Remove(path)
		}
	}
	return atomicfile.WriteFile(filepath.Join(s.dir, name), payload, 0o600)
}

func (s *InstallationAuthorityStore) assertDirectory() error {
	if err := rejectSymlinkedPath(s.dir); err != nil {
		return err
	}
	info, err := os.Lstat(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", s.dir)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf(
			"%s is mode %04o, which lets another account replace its contents",
			s.dir, info.Mode().Perm(),
		)
	}
	return nil
}

func rejectSymlinkedPath(path string) error {
	prefix := string(filepath.Separator)
	trimmed := strings.TrimPrefix(filepath.Clean(path), string(filepath.Separator))
	for part := range strings.SplitSeq(trimmed, string(filepath.Separator)) {
		prefix = filepath.Join(prefix, part)
		info, err := os.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", prefix)
		}
	}
	return nil
}
