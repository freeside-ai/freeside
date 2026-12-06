package publish

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const installationAuthoritySnapshotVersion = 1

type InstallationAuthorityDocument struct {
	Version       int                          `json:"version"`
	Registrations []InstallationAuthorityEntry `json:"registrations"`
}

type InstallationAuthorityEntry struct {
	RegistrationID        int64                       `json:"registration_id"`
	ActiveEpoch           int64                       `json:"active_epoch"`
	DurableIntentRevision int64                       `json:"durable_intent_revision"`
	TrustedOwners         []TrustedOwnerRecord        `json:"trusted_owners"`
	TrustedInstallations  []TrustedInstallationRecord `json:"trusted_installations"`
	Pending               *PendingEnvelopeRecord      `json:"pending"`
}

type TrustedOwnerRecord struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type TrustedInstallationRecord struct {
	InstallationID int64   `json:"installation_id"`
	Account        string  `json:"account"`
	AccountID      int64   `json:"account_id"`
	RepositoryIDs  []int64 `json:"repository_ids"`
}

type PendingEnvelopeRecord struct {
	ActiveEpoch            int64     `json:"active_epoch"`
	DurableIntentRevision  int64     `json:"durable_intent_revision"`
	ExpectedAccount        string    `json:"expected_account"`
	ExpectedAccountID      int64     `json:"expected_account_id"`
	InstallationID         *int64    `json:"installation_id"`
	CurrentRepositoryIDs   []int64   `json:"current_repository_ids"`
	ExpectedRepositoryIDs  []int64   `json:"expected_repository_ids"`
	RequiredRepositoryMode string    `json:"required_repository_mode"`
	ExpiresAt              time.Time `json:"expires_at"`
}

func (p PendingEnvelopeRecord) installationID() int64 {
	if p.InstallationID == nil {
		return 0
	}
	return *p.InstallationID
}

func (d InstallationAuthorityDocument) Validate() error {
	if d.Version != installationAuthoritySnapshotVersion {
		return fmt.Errorf(
			"installation authority: document version %d is not %d: %w",
			d.Version, installationAuthoritySnapshotVersion, ErrInstallationAuthoritySnapshot,
		)
	}
	seen := make(map[int64]struct{}, len(d.Registrations))
	for _, entry := range d.Registrations {
		if _, duplicate := seen[entry.RegistrationID]; duplicate {
			return fmt.Errorf(
				"installation authority: registration %d appears twice: %w",
				entry.RegistrationID, ErrInstallationAuthoritySnapshot,
			)
		}
		seen[entry.RegistrationID] = struct{}{}
		if err := entry.validate(); err != nil {
			return err
		}
	}
	return nil
}

func (e InstallationAuthorityEntry) validate() error {
	if e.RegistrationID <= 0 {
		return newSnapshotError("registration id %d is not positive", e.RegistrationID)
	}
	if e.ActiveEpoch <= 0 || e.DurableIntentRevision <= 0 {
		return newSnapshotError(
			"registration %d has a non-positive epoch or durable intent revision",
			e.RegistrationID,
		)
	}
	if err := e.validateOwners(); err != nil {
		return err
	}
	if err := e.validateInstallations(); err != nil {
		return err
	}
	return e.validatePending()
}

func (e InstallationAuthorityEntry) validateOwners() error {
	seen := make(map[int64]struct{}, len(e.TrustedOwners))
	for _, owner := range e.TrustedOwners {
		if owner.ID <= 0 {
			return newSnapshotError(
				"registration %d has a trusted owner with a non-positive id", e.RegistrationID,
			)
		}
		if err := validateOwnerLogin(owner.Login); err != nil {
			return newSnapshotError(
				"registration %d has an invalid trusted owner login: %v", e.RegistrationID, err,
			)
		}
		if _, duplicate := seen[owner.ID]; duplicate {
			return newSnapshotError(
				"registration %d lists trusted owner %d twice", e.RegistrationID, owner.ID,
			)
		}
		seen[owner.ID] = struct{}{}
	}
	return nil
}

func (e InstallationAuthorityEntry) validateInstallations() error {
	if e.TrustedInstallations == nil {
		return newSnapshotError(
			"registration %d omits trusted_installations; author an empty array to trust none",
			e.RegistrationID,
		)
	}
	installations := make(map[int64]struct{}, len(e.TrustedInstallations))
	accounts := make(map[trustedOwnerKey]int64, len(e.TrustedInstallations))
	repositories := make(map[int64]int64)
	for _, binding := range e.TrustedInstallations {
		if binding.InstallationID <= 0 || binding.AccountID <= 0 {
			return newSnapshotError(
				"registration %d has a binding with a non-positive installation or account id",
				e.RegistrationID,
			)
		}
		if err := validateOwnerLogin(binding.Account); err != nil {
			return newSnapshotError(
				"registration %d has an invalid binding account: %v", e.RegistrationID, err,
			)
		}
		if _, duplicate := installations[binding.InstallationID]; duplicate {
			return newSnapshotError(
				"registration %d binds installation %d twice",
				e.RegistrationID, binding.InstallationID,
			)
		}
		installations[binding.InstallationID] = struct{}{}
		account := trustedOwnerKey{login: strings.ToLower(binding.Account), id: binding.AccountID}
		if prior, duplicate := accounts[account]; duplicate && prior != binding.InstallationID {
			return newSnapshotError(
				"registration %d binds account %d to installations %d and %d",
				e.RegistrationID, binding.AccountID, prior, binding.InstallationID,
			)
		}
		accounts[account] = binding.InstallationID
		if err := validateAuthoredRepositoryIDs(binding.RepositoryIDs, false); err != nil {
			return newSnapshotError(
				"registration %d installation %d: %v",
				e.RegistrationID, binding.InstallationID, err,
			)
		}
		for _, repositoryID := range binding.RepositoryIDs {
			if prior, duplicate := repositories[repositoryID]; duplicate && prior != binding.InstallationID {
				return newSnapshotError(
					"registration %d binds repository %d to installations %d and %d",
					e.RegistrationID, repositoryID, prior, binding.InstallationID,
				)
			}
			repositories[repositoryID] = binding.InstallationID
		}
	}
	return nil
}

func (e InstallationAuthorityEntry) validatePending() error {
	if e.Pending == nil {
		return nil
	}
	pending := *e.Pending
	if pending.InstallationID == nil {
		return newSnapshotError(
			"registration %d pending envelope omits installation_id; author 0 for an install "+
				"GitHub has not numbered yet", e.RegistrationID,
		)
	}
	if pending.ActiveEpoch <= 0 || pending.DurableIntentRevision <= 0 ||
		pending.ExpectedAccountID <= 0 || pending.installationID() < 0 ||
		pending.RequiredRepositoryMode != "selected" || pending.ExpiresAt.IsZero() {
		return newSnapshotError("registration %d has an invalid pending envelope", e.RegistrationID)
	}
	if err := validateOwnerLogin(pending.ExpectedAccount); err != nil {
		return newSnapshotError(
			"registration %d has an invalid pending expected account: %v", e.RegistrationID, err,
		)
	}
	if err := validateAuthoredRepositoryIDs(pending.CurrentRepositoryIDs, true); err != nil {
		return newSnapshotError(
			"registration %d pending current repository IDs: %v", e.RegistrationID, err,
		)
	}
	if err := validateAuthoredRepositoryIDs(pending.ExpectedRepositoryIDs, false); err != nil {
		return newSnapshotError(
			"registration %d pending expected repository IDs: %v", e.RegistrationID, err,
		)
	}
	if !isRepositorySubset(pending.CurrentRepositoryIDs, pending.ExpectedRepositoryIDs) {
		return newSnapshotError(
			"registration %d pending current repository IDs are not a subset of the expected set",
			e.RegistrationID,
		)
	}
	return e.validatePendingAgainstBindings(pending)
}

func (e InstallationAuthorityEntry) validatePendingAgainstBindings(pending PendingEnvelopeRecord) error {
	if pending.installationID() == 0 && len(pending.CurrentRepositoryIDs) != 0 {
		return newSnapshotError(
			"registration %d pending envelope without an installation carries a current repository set",
			e.RegistrationID,
		)
	}
	account := strings.ToLower(pending.ExpectedAccount)
	for _, binding := range e.TrustedInstallations {
		sameAccount := strings.ToLower(binding.Account) == account &&
			binding.AccountID == pending.ExpectedAccountID
		if !sameAccount {
			continue
		}
		if pending.installationID() == 0 {
			return newSnapshotError(
				"registration %d pending envelope omits the known installation identity",
				e.RegistrationID,
			)
		}
		if binding.InstallationID != pending.installationID() {
			return newSnapshotError(
				"registration %d pending envelope names a second installation for a bound account",
				e.RegistrationID,
			)
		}
	}
	if pending.installationID() <= 0 {
		return nil
	}
	for _, binding := range e.TrustedInstallations {
		if binding.InstallationID != pending.installationID() {
			continue
		}
		if strings.ToLower(binding.Account) != account ||
			binding.AccountID != pending.ExpectedAccountID ||
			!slices.Equal(binding.RepositoryIDs, pending.CurrentRepositoryIDs) {
			return newSnapshotError(
				"registration %d pending envelope does not bind the current trusted installation state",
				e.RegistrationID,
			)
		}
		return nil
	}
	if len(pending.CurrentRepositoryIDs) != 0 {
		return newSnapshotError(
			"registration %d pending envelope carries an unbound current repository set",
			e.RegistrationID,
		)
	}
	return nil
}

func (d InstallationAuthorityDocument) Encode() ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	payload, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("installation authority: encode: %w", err)
	}
	return append(payload, '\n'), nil
}

func DecodeInstallationAuthorityDocument(payload []byte) (InstallationAuthorityDocument, error) {
	if !utf8.Valid(payload) {
		return InstallationAuthorityDocument{}, fmt.Errorf(
			"installation authority: decode: payload is not valid UTF-8: %w",
			ErrInstallationAuthoritySnapshot,
		)
	}
	var document InstallationAuthorityDocument
	if err := strictjson.Decode(payload, &document, strictjson.RejectInvalidUTF8, strictjson.NoLimit); err != nil {
		if errors.Is(err, strictjson.ErrInvalidUTF8) {
			return InstallationAuthorityDocument{}, fmt.Errorf(
				"installation authority: decode: payload is not valid UTF-8: %w",
				ErrInstallationAuthoritySnapshot,
			)
		}
		if errors.Is(err, strictjson.ErrTrailingData) {
			return InstallationAuthorityDocument{}, fmt.Errorf(
				"installation authority: decode: trailing data after the document: %w",
				ErrInstallationAuthoritySnapshot,
			)
		}
		return InstallationAuthorityDocument{}, fmt.Errorf(
			"installation authority: decode: %w: %w", err, ErrInstallationAuthoritySnapshot,
		)
	}
	if err := requireAuthoredKeys(payload); err != nil {
		return InstallationAuthorityDocument{}, fmt.Errorf(
			"installation authority: decode: %w: %w", err, ErrInstallationAuthoritySnapshot,
		)
	}
	if err := document.Validate(); err != nil {
		return InstallationAuthorityDocument{}, err
	}
	return document, nil
}

func (d InstallationAuthorityDocument) entry(registrationID int64) (InstallationAuthorityEntry, error) {
	for _, entry := range d.Registrations {
		if entry.RegistrationID == registrationID {
			return entry, nil
		}
	}
	return InstallationAuthorityEntry{}, fmt.Errorf(
		"installation authority: registration %d has no authority entry: %w",
		registrationID, ErrInstallationAuthoritySnapshot,
	)
}

func (e InstallationAuthorityEntry) authority() InstallationAuthority {
	authority := InstallationAuthority{
		ActiveEpoch:           e.ActiveEpoch,
		DurableIntentRevision: e.DurableIntentRevision,
	}
	for _, owner := range e.TrustedOwners {
		authority.TrustedOwners = append(authority.TrustedOwners, TrustedOwner(owner))
	}
	for _, binding := range e.TrustedInstallations {
		authority.TrustedInstallations = append(authority.TrustedInstallations, TrustedInstallation{
			RegistrationID: e.RegistrationID,
			InstallationID: binding.InstallationID,
			Account:        binding.Account,
			AccountID:      binding.AccountID,
			RepositoryIDs:  slices.Clone(binding.RepositoryIDs),
		})
	}
	if e.Pending != nil {
		authority.Pending = &PendingInstallationEnvelope{
			ActiveEpoch:            e.Pending.ActiveEpoch,
			DurableIntentRevision:  e.Pending.DurableIntentRevision,
			RegistrationID:         e.RegistrationID,
			ExpectedAccount:        e.Pending.ExpectedAccount,
			ExpectedAccountID:      e.Pending.ExpectedAccountID,
			InstallationID:         e.Pending.installationID(),
			CurrentRepositoryIDs:   slices.Clone(e.Pending.CurrentRepositoryIDs),
			ExpectedRepositoryIDs:  slices.Clone(e.Pending.ExpectedRepositoryIDs),
			RequiredRepositoryMode: e.Pending.RequiredRepositoryMode,
			ExpiresAt:              e.Pending.ExpiresAt,
		}
	}
	return authority
}

func validateAuthoredRepositoryIDs(ids []int64, emptyAllowed bool) error {
	canonical, err := canonicalRepositoryIDs(ids, emptyAllowed)
	if err != nil {
		return err
	}
	if !slices.Equal(ids, canonical) {
		return errors.New("repository IDs are not in canonical ascending order")
	}
	return nil
}

func newSnapshotError(format string, args ...any) error {
	return fmt.Errorf(
		"installation authority: %s: %w",
		fmt.Sprintf(format, args...),
		ErrInstallationAuthoritySnapshot,
	)
}

func requireAuthoredKeys(payload []byte) error {
	document, err := jsonObject(payload)
	if err != nil || document == nil {
		return nil
	}
	if err := requireKeys(document, "document", "version", "registrations"); err != nil {
		return err
	}
	entries, err := jsonArray(document["registrations"])
	if err != nil {
		return nil
	}
	for _, raw := range entries {
		if err := requireEntryKeys(raw); err != nil {
			return err
		}
	}
	return nil
}

func requireEntryKeys(raw json.RawMessage) error {
	entry, err := jsonObject(raw)
	if err != nil || entry == nil {
		return nil
	}
	if err := requireKeys(entry, "registration", "registration_id", "active_epoch",
		"durable_intent_revision", "trusted_owners", "trusted_installations", "pending"); err != nil {
		return err
	}
	if err := requireElementKeys(entry["trusted_owners"], "trusted owner", "login", "id"); err != nil {
		return err
	}
	if err := requireElementKeys(entry["trusted_installations"], "trusted installation",
		"installation_id", "account", "account_id", "repository_ids"); err != nil {
		return err
	}
	pending, err := jsonObject(entry["pending"])
	if err != nil || pending == nil {
		return nil
	}
	return requireKeys(pending, "pending envelope", "active_epoch", "durable_intent_revision",
		"expected_account", "expected_account_id", "installation_id", "current_repository_ids",
		"expected_repository_ids", "required_repository_mode", "expires_at")
}

func requireElementKeys(raw json.RawMessage, shape string, keys ...string) error {
	elements, err := jsonArray(raw)
	if err != nil {
		return nil
	}
	for _, element := range elements {
		object, err := jsonObject(element)
		if err != nil || object == nil {
			continue
		}
		if err := requireKeys(object, shape, keys...); err != nil {
			return err
		}
	}
	return nil
}

func requireKeys(object map[string]json.RawMessage, shape string, keys ...string) error {
	for _, key := range keys {
		if _, present := object[key]; !present {
			return fmt.Errorf("%s omits %q", shape, key)
		}
	}
	return nil
}

func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	return object, nil
}

func jsonArray(raw json.RawMessage) ([]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, err
	}
	return elements, nil
}
