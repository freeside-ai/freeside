package publish

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const installationJanitorJournalVersion = 1

type janitorAction string

const (
	janitorActionRemoval    janitorAction = "removal"
	janitorActionQuarantine janitorAction = "quarantine"
)

var allJanitorActions = []janitorAction{
	janitorActionRemoval,
	janitorActionQuarantine,
}

func (a janitorAction) valid() bool {
	return slices.Contains(allJanitorActions, a)
}

type janitorJournal struct {
	Version     int                       `json:"version"`
	Quarantined []quarantinedInstallation `json:"quarantined"`
	Entries     []janitorAuditEntry       `json:"entries"`
}

type quarantinedInstallation struct {
	RegistrationID int64     `json:"registration_id"`
	InstallationID int64     `json:"installation_id"`
	RecordedAt     time.Time `json:"recorded_at"`
}

type janitorAuditEntry struct {
	Action                janitorAction             `json:"action"`
	RequestedAt           time.Time                 `json:"requested_at"`
	RegistrationID        int64                     `json:"registration_id"`
	InstallationID        int64                     `json:"installation_id"`
	AccountID             int64                     `json:"account_id"`
	Reason                InstallationRemovalReason `json:"reason"`
	ObservedRepositoryIDs []int64                   `json:"observed_repository_ids"`
}

func (j janitorJournal) validate() error {
	if j.Version != installationJanitorJournalVersion {
		return fmt.Errorf(
			"installation janitor journal: version %d is not %d",
			j.Version, installationJanitorJournalVersion,
		)
	}
	seen := make(map[quarantineKey]struct{}, len(j.Quarantined))
	for _, quarantined := range j.Quarantined {
		if quarantined.RegistrationID <= 0 || quarantined.InstallationID <= 0 {
			return errors.New("installation janitor journal: quarantine entry has a non-positive id")
		}
		if quarantined.RecordedAt.IsZero() {
			return errors.New("installation janitor journal: quarantine entry has no timestamp")
		}
		key := quarantineKey{
			registrationID: quarantined.RegistrationID,
			installationID: quarantined.InstallationID,
		}
		if _, duplicate := seen[key]; duplicate {
			return fmt.Errorf(
				"installation janitor journal: installation %d is quarantined twice",
				quarantined.InstallationID,
			)
		}
		seen[key] = struct{}{}
	}
	for _, entry := range j.Entries {
		if err := entry.validate(); err != nil {
			return err
		}
		if entry.Action != janitorActionQuarantine {
			continue
		}
		key := quarantineKey{
			registrationID: entry.RegistrationID,
			installationID: entry.InstallationID,
		}
		if _, ok := seen[key]; !ok {
			return fmt.Errorf(
				"installation janitor journal: installation %d has a quarantine record but no quarantine entry",
				entry.InstallationID,
			)
		}
	}
	return nil
}

func (e janitorAuditEntry) validate() error {
	if !e.Action.valid() {
		return fmt.Errorf("installation janitor journal: unknown action %q", e.Action)
	}
	if !e.Reason.valid() {
		return fmt.Errorf("installation janitor journal: unknown removal reason %q", e.Reason)
	}
	if e.RegistrationID <= 0 || e.InstallationID <= 0 || e.AccountID <= 0 {
		return errors.New("installation janitor journal: audit entry has a non-positive id")
	}
	if e.RequestedAt.IsZero() {
		return errors.New("installation janitor journal: audit entry has no timestamp")
	}
	if len(e.ObservedRepositoryIDs) == 0 {
		return nil
	}
	if err := validateAuthoredRepositoryIDs(e.ObservedRepositoryIDs, false); err != nil {
		return fmt.Errorf("installation janitor journal: audit entry: %w", err)
	}
	return nil
}

type quarantineKey struct {
	registrationID int64
	installationID int64
}

func (j janitorJournal) encode() ([]byte, error) {
	if err := j.validate(); err != nil {
		return nil, err
	}
	payload, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("installation janitor journal: encode: %w", err)
	}
	return append(payload, '\n'), nil
}

func decodeJanitorJournal(payload []byte) (janitorJournal, error) {
	if !utf8.Valid(payload) {
		return janitorJournal{}, errors.New("installation janitor journal: decode: payload is not valid UTF-8")
	}
	var journal janitorJournal
	if err := strictjson.Decode(payload, &journal, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrInvalidUTF8) {
			return janitorJournal{}, errors.New("installation janitor journal: decode: payload is not valid UTF-8")
		}
		if errors.Is(err, strictjson.ErrTrailingData) {
			return janitorJournal{}, errors.New("installation janitor journal: decode: trailing data after the journal")
		}
		return janitorJournal{}, fmt.Errorf("installation janitor journal: decode: %w", err)
	}
	if err := requireJournalKeys(payload); err != nil {
		return janitorJournal{}, fmt.Errorf("installation janitor journal: decode: %w", err)
	}
	if err := journal.validate(); err != nil {
		return janitorJournal{}, err
	}
	return journal, nil
}

func (j janitorJournal) record(entry janitorAuditEntry) janitorJournal {
	updated := janitorJournal{
		Version:     installationJanitorJournalVersion,
		Quarantined: slices.Clone(j.Quarantined),
		Entries:     append(slices.Clone(j.Entries), entry),
	}
	if entry.Action != janitorActionQuarantine {
		return updated
	}
	for _, quarantined := range updated.Quarantined {
		if quarantined.RegistrationID == entry.RegistrationID &&
			quarantined.InstallationID == entry.InstallationID {
			return updated
		}
	}
	updated.Quarantined = append(updated.Quarantined, quarantinedInstallation{
		RegistrationID: entry.RegistrationID,
		InstallationID: entry.InstallationID,
		RecordedAt:     entry.RequestedAt,
	})
	return updated
}

func (j janitorJournal) rotate(target, maxBytes int) (live, archive []byte, ok bool, err error) {
	withEntries := func(entries []janitorAuditEntry) janitorJournal {
		return janitorJournal{
			Version:     installationJanitorJournalVersion,
			Quarantined: slices.Clone(j.Quarantined),
			Entries:     slices.Clone(entries),
		}
	}
	split := func(moved int) (janitorJournal, janitorJournal) {
		return withEntries(j.Entries[moved:]), withEntries(j.Entries[:moved])
	}
	older := len(j.Entries) - 1
	if older < 1 {
		return nil, nil, false, nil
	}
	var searchErr error
	moved := 1 + sort.Search(older, func(index int) bool {
		if searchErr != nil {
			return true
		}
		candidate, _ := split(index + 1)
		payload, err := candidate.encode()
		if err != nil {
			searchErr = err
			return true
		}
		return len(payload) <= target
	})
	if searchErr != nil {
		return nil, nil, false, searchErr
	}
	moved = min(moved, older)
	liveJournal, archiveJournal := split(moved)
	if live, err = liveJournal.encode(); err != nil {
		return nil, nil, false, err
	}
	if len(live) > maxBytes {
		return nil, nil, false, nil
	}
	if archive, err = archiveJournal.encode(); err != nil {
		return nil, nil, false, err
	}
	return live, archive, true, nil
}

func applyQuarantine(
	entry InstallationAuthorityEntry,
	quarantined []quarantinedInstallation,
) (InstallationAuthorityEntry, error) {
	withdrawn := make(map[int64]struct{}, len(quarantined))
	for _, record := range quarantined {
		if record.RegistrationID == entry.RegistrationID {
			withdrawn[record.InstallationID] = struct{}{}
		}
	}
	if len(withdrawn) == 0 {
		return entry, nil
	}

	if entry.Pending != nil && entry.Pending.installationID() > 0 {
		if _, ok := withdrawn[entry.Pending.installationID()]; ok {
			entry.Pending = nil
		}
	}

	bindings := make([]TrustedInstallationRecord, 0, len(entry.TrustedInstallations))
	dropped := false
	for _, binding := range entry.TrustedInstallations {
		if _, ok := withdrawn[binding.InstallationID]; ok {
			dropped = true
			continue
		}
		bindings = append(bindings, binding)
	}
	if !dropped {
		return entry, nil
	}
	if entry.Pending != nil {
		return InstallationAuthorityEntry{}, fmt.Errorf(
			"installation authority: registration %d still binds a quarantined installation "+
				"while carrying a pending envelope: %w",
			entry.RegistrationID, ErrInstallationAuthoritySnapshot,
		)
	}
	entry.TrustedInstallations = bindings

	if err := entry.validate(); err != nil {
		return InstallationAuthorityEntry{}, err
	}
	return entry, nil
}

func requireJournalKeys(payload []byte) error {
	journal, err := jsonObject(payload)
	if err != nil || journal == nil {
		return nil
	}
	if err := requireKeys(journal, "journal", "version", "quarantined", "entries"); err != nil {
		return err
	}
	if err := requireElementKeys(journal["quarantined"], "quarantine record",
		"registration_id", "installation_id", "recorded_at"); err != nil {
		return err
	}
	return requireElementKeys(journal["entries"], "audit entry", "action", "requested_at",
		"registration_id", "installation_id", "account_id", "reason", "observed_repository_ids")
}
