package publish

import (
	"context"
	"errors"
	"fmt"
)

type CredentialFindingCode string

const (
	CredentialFindingBadPermissions     CredentialFindingCode = "bad_keystore_permissions" //nolint:gosec // diagnostic vocabulary, not a credential
	CredentialFindingMissingKey         CredentialFindingCode = "missing_machine_key"
	CredentialFindingVisibilityMismatch CredentialFindingCode = "visibility_mismatch"
	CredentialFindingMetadataMismatch   CredentialFindingCode = "registration_metadata_mismatch"
	CredentialFindingJanitorInactive    CredentialFindingCode = "janitor_inactive"
	CredentialFindingJanitorFailed      CredentialFindingCode = "janitor_registration_failed"
	CredentialFindingJanitorChurning    CredentialFindingCode = "janitor_removal_churn"
	CredentialFindingJanitorIncomplete  CredentialFindingCode = "janitor_reconciliation_incomplete"
	CredentialFindingLegacyLayout       CredentialFindingCode = "legacy_singleton_layout"
	CredentialFindingReusedMachineKey   CredentialFindingCode = "reused_machine_key"
	CredentialFindingUnreadableRecord   CredentialFindingCode = "unreadable_registration" //nolint:gosec // diagnostic vocabulary, not a credential
	CredentialFindingUnexpectedEntry    CredentialFindingCode = "unexpected_keystore_entry"
)

var AllCredentialFindingCodes = []CredentialFindingCode{
	CredentialFindingBadPermissions,
	CredentialFindingMissingKey,
	CredentialFindingVisibilityMismatch,
	CredentialFindingMetadataMismatch,
	CredentialFindingJanitorInactive,
	CredentialFindingJanitorFailed,
	CredentialFindingJanitorChurning,
	CredentialFindingJanitorIncomplete,
	CredentialFindingLegacyLayout,
	CredentialFindingReusedMachineKey,
	CredentialFindingUnreadableRecord,
	CredentialFindingUnexpectedEntry,
}

func (c CredentialFindingCode) valid() bool {
	switch c {
	case CredentialFindingBadPermissions,
		CredentialFindingMissingKey,
		CredentialFindingVisibilityMismatch,
		CredentialFindingMetadataMismatch,
		CredentialFindingJanitorInactive,
		CredentialFindingJanitorFailed,
		CredentialFindingJanitorChurning,
		CredentialFindingJanitorIncomplete,
		CredentialFindingLegacyLayout,
		CredentialFindingReusedMachineKey,
		CredentialFindingUnreadableRecord,
		CredentialFindingUnexpectedEntry:
		return true
	default:
		return false
	}
}

func credentialFinding(
	code CredentialFindingCode,
	registrationID, ownerID int64,
	keyID string,
) CredentialFinding {
	if !code.valid() {
		panic("publish: invalid credential finding code")
	}
	return CredentialFinding{
		Code: code, RegistrationID: registrationID, OwnerID: ownerID, KeyID: keyID,
	}
}

type CredentialFinding struct {
	Code           CredentialFindingCode
	RegistrationID int64
	OwnerID        int64
	KeyID          string
}

type janitorFaultSource interface {
	RegistrationFaults() []JanitorRegistrationFault
}

type janitorChurnSource interface {
	ChurningRegistrations() []JanitorRegistrationChurn
}

type janitorIncompleteSource interface {
	IncompleteRegistrations() []JanitorRegistrationIncomplete
}

type CredentialDoctor struct {
	onboarder *CredentialOnboarder
	janitor   JanitorStatus
}

func NewCredentialDoctor(onboarder *CredentialOnboarder, janitor JanitorStatus) *CredentialDoctor {
	return &CredentialDoctor{onboarder: onboarder, janitor: janitor}
}

func (d *CredentialDoctor) Check(
	ctx context.Context,
	expected []AppRegistration,
) ([]CredentialFinding, error) {
	if d == nil || d.onboarder == nil || d.onboarder.keystore == nil {
		return nil, errors.New("credential doctor: nil dependency")
	}
	for _, registration := range expected {
		if err := registration.validate(); err != nil {
			return nil, fmt.Errorf("credential doctor: %w", err)
		}
	}

	legacy, err := d.onboarder.keystore.hasLegacyLayout()
	if err != nil {
		if errors.Is(err, ErrCredentialPermissions) {
			return []CredentialFinding{credentialFinding(CredentialFindingBadPermissions, 0, 0, "")}, nil
		}
		return nil, fmt.Errorf("credential doctor: inspect legacy layout: %w", err)
	}
	if legacy {
		return []CredentialFinding{credentialFinding(CredentialFindingLegacyLayout, 0, 0, "")}, nil
	}

	var findings []CredentialFinding
	unexpected, err := d.onboarder.keystore.UnexpectedEntries()
	if err != nil {
		if errors.Is(err, ErrCredentialPermissions) {
			return []CredentialFinding{credentialFinding(CredentialFindingBadPermissions, 0, 0, "")}, nil
		}
		return nil, fmt.Errorf("credential doctor: inspect keystore entries: %w", err)
	}
	if len(unexpected) > 0 {
		findings = append(findings, credentialFinding(CredentialFindingUnexpectedEntry, 0, 0, ""))
	}

	apps, err := d.onboarder.keystore.ListApps()
	if err != nil {
		var unreadable *UnreadableRegistrationError
		var ownerID int64
		if errors.As(err, &unreadable) {
			ownerID = unreadable.OwnerID
		}
		switch {
		case errors.Is(err, ErrCredentialPermissions):
			return append(findings, credentialFinding(CredentialFindingBadPermissions, 0, ownerID, "")), nil
		case errors.Is(err, ErrNoAppCredentials), errors.Is(err, ErrNoAppRegistration):
			return append(findings, credentialFinding(CredentialFindingMissingKey, 0, ownerID, "")), nil
		case errors.Is(err, ErrUnreadableRegistration):
			return append(findings, credentialFinding(CredentialFindingUnreadableRecord, 0, ownerID, "")), nil
		default:
			return nil, fmt.Errorf("credential doctor: inspect keystore: %w", err)
		}
	}

	localByOwner := make(map[int64]AppCredentials, len(apps))
	for _, app := range apps {
		localByOwner[app.OwnerID] = app
	}
	firstByKey := make(map[string]AppCredentials, len(apps))
	reusedKeyIDs := make(map[string]struct{})
	for _, app := range apps {
		if first, ok := firstByKey[app.KeyID]; ok && first.AppID != app.AppID {
			reusedKeyIDs[app.KeyID] = struct{}{}
			findings = append(findings, credentialFinding(
				CredentialFindingReusedMachineKey,
				app.AppID,
				app.OwnerID,
				app.KeyID,
			))
			continue
		}
		firstByKey[app.KeyID] = app
	}

	checked := make(map[int64]struct{}, len(apps))
	for _, registration := range expected {
		app, ok := localByOwner[registration.OwnerID]
		if !ok {
			findings = append(findings, credentialFinding(
				CredentialFindingMissingKey,
				registration.AppID,
				registration.OwnerID,
				"",
			))
			continue
		}
		checked[app.OwnerID] = struct{}{}
		if !sameRegistration(app.Registration(), registration) {
			findings = append(findings, credentialFinding(
				CredentialFindingMetadataMismatch,
				registration.AppID,
				registration.OwnerID,
				"",
			))
			continue
		}
		if _, reused := reusedKeyIDs[app.KeyID]; reused {
			continue
		}
		appFindings, err := d.checkApp(ctx, app)
		if err != nil {
			return findings, err
		}
		findings = append(findings, appFindings...)
	}
	for _, app := range apps {
		if _, ok := checked[app.OwnerID]; ok {
			continue
		}
		if _, reused := reusedKeyIDs[app.KeyID]; reused {
			continue
		}
		appFindings, err := d.checkApp(ctx, app)
		if err != nil {
			return findings, err
		}
		findings = append(findings, appFindings...)
	}
	return findings, nil
}

func (d *CredentialDoctor) janitorCode(registrationID int64) CredentialFindingCode {
	if faults, ok := d.janitor.(janitorFaultSource); ok {
		for _, fault := range faults.RegistrationFaults() {
			if fault.RegistrationID == registrationID {
				return CredentialFindingJanitorFailed
			}
		}
	}
	if churn, ok := d.janitor.(janitorChurnSource); ok {
		for _, registration := range churn.ChurningRegistrations() {
			if registration.RegistrationID == registrationID {
				return CredentialFindingJanitorChurning
			}
		}
	}
	if incomplete, ok := d.janitor.(janitorIncompleteSource); ok {
		for _, registration := range incomplete.IncompleteRegistrations() {
			if registration.RegistrationID == registrationID {
				return CredentialFindingJanitorIncomplete
			}
		}
	}
	return CredentialFindingJanitorInactive
}

func (d *CredentialDoctor) checkApp(
	ctx context.Context,
	app AppCredentials,
) ([]CredentialFinding, error) {
	err := d.onboarder.verifyRegistration(ctx, app.Registration(), app.Key)
	switch {
	case errors.Is(err, ErrAppVisibilityMismatch):
		return []CredentialFinding{credentialFinding(
			CredentialFindingVisibilityMismatch,
			app.AppID,
			app.OwnerID,
			"",
		)}, nil
	case errors.Is(err, ErrAppRegistrationMismatch):
		return []CredentialFinding{credentialFinding(
			CredentialFindingMetadataMismatch,
			app.AppID,
			app.OwnerID,
			"",
		)}, nil
	case err != nil:
		return nil, fmt.Errorf("credential doctor: registration %d: %w", app.AppID, err)
	}
	if d.janitor == nil || !d.janitor.ActiveFor(app.AppID) {
		return []CredentialFinding{credentialFinding(
			d.janitorCode(app.AppID),
			app.AppID,
			app.OwnerID,
			"",
		)}, nil
	}
	return nil, nil
}
