package publish

import (
	"slices"
	"testing"
	"time"
)

func trustedAuthorityCovers(
	app AppCredentials, snapshot InstallationAuthority, repositoryID int64, now time.Time,
) (bool, error) {
	validated, err := validateInstallationAuthority(app, snapshot, now)
	if err != nil {
		return false, err
	}
	for _, binding := range validated.trusted {
		if slices.Contains(binding.repositoryIDs, repositoryID) {
			return true, nil
		}
	}
	return false, nil
}

func TestInstallationAuthorityValidatesItsCredentialBinding(t *testing.T) {
	t.Parallel()
	const (
		appID        = int64(12345)
		ownerID      = int64(67890)
		repositoryID = int64(1278475858)
	)
	app := AppCredentials{
		Owner: "freeside-ai", OwnerID: ownerID,
		Visibility: AppVisibilityPublic, AppID: appID,
	}
	authority := InstallationAuthority{
		ActiveEpoch: 1, DurableIntentRevision: 1,
		TrustedOwners: []TrustedOwner{{Login: "freeside-ai", ID: ownerID}},
		TrustedInstallations: []TrustedInstallation{{
			RegistrationID: appID, InstallationID: 777,
			Account: "freeside-ai", AccountID: ownerID,
			RepositoryIDs: []int64{repositoryID},
		}},
	}

	allowed, err := trustedAuthorityCovers(
		app, authority, repositoryID, time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC),
	)
	if err != nil || !allowed {
		t.Fatalf("allowed = %t, error = %v, want true, nil", allowed, err)
	}
	allowed, err = trustedAuthorityCovers(
		app, authority, repositoryID+1, time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC),
	)
	if err != nil || allowed {
		t.Fatalf("unrelated allowed = %t, error = %v, want false, nil", allowed, err)
	}

	authority.TrustedInstallations[0].RegistrationID++
	if _, err := trustedAuthorityCovers(
		app, authority, repositoryID, time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC),
	); err == nil {
		t.Fatal("mismatched registration unexpectedly passed credential-bound validation")
	}
	authority.TrustedInstallations[0].RegistrationID = appID
	for _, withdrawn := range [][]int64{{777}, {0}, {778, 778}} {
		authority.QuarantinedInstallationIDs = withdrawn
		if allowed, err := trustedAuthorityCovers(app, authority, repositoryID, time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)); err == nil || allowed {
			t.Fatalf("invalid/withdrawn authority %v accepted: %v, %v", withdrawn, allowed, err)
		}
	}
}

func TestTrustedOwnerNeedsBothLoginAndID(t *testing.T) {
	t.Parallel()
	const repositoryID = int64(1278475858)
	app := AppCredentials{
		Owner: "freeside-ai", OwnerID: 67890,
		Visibility: AppVisibilityPublic, AppID: 12345,
	}
	at := time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC)
	bound := func(account string, accountID int64) InstallationAuthority {
		return InstallationAuthority{
			ActiveEpoch: 1, DurableIntentRevision: 1,
			TrustedOwners: []TrustedOwner{
				{Login: "freeside-ai", ID: 67890},
				{Login: "partner", ID: 202},
			},
			TrustedInstallations: []TrustedInstallation{{
				RegistrationID: 12345, InstallationID: 777,
				Account: account, AccountID: accountID,
				RepositoryIDs: []int64{repositoryID},
			}},
		}
	}
	if allowed, err := trustedAuthorityCovers(app, bound("partner", 202), repositoryID, at); err != nil || !allowed {
		t.Fatalf("trusted owner = %t, %v, want allowed", allowed, err)
	}
	for _, account := range []struct {
		login string
		id    int64
	}{{"partner", 303}, {"renamed", 202}} {
		if _, err := trustedAuthorityCovers(app, bound(account.login, account.id), repositoryID, at); err == nil {
			t.Errorf("binding %s/%d inherited a trusted owner's authority", account.login, account.id)
		}
	}
}
