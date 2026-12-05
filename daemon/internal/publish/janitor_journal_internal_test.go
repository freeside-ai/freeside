package publish

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRotateMovesTheFewestOldestEntriesAndKeepsTheNewestLive(t *testing.T) {
	t.Parallel()
	journal := janitorJournal{
		Version:     installationJanitorJournalVersion,
		Quarantined: []quarantinedInstallation{},
		Entries:     []janitorAuditEntry{},
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for offset := int64(1); offset <= 6; offset++ {
		journal = journal.record(janitorAuditEntry{
			Action:         janitorActionRemoval,
			RequestedAt:    at,
			RegistrationID: 501,
			InstallationID: 100 + offset,
			AccountID:      101,
			Reason:         InstallationRemovalUnbound,
		})
	}
	withEntries := func(entries []janitorAuditEntry) int {
		t.Helper()
		payload, err := janitorJournal{
			Version:     journal.Version,
			Quarantined: journal.Quarantined,
			Entries:     entries,
		}.encode()
		if err != nil {
			t.Fatal(err)
		}
		return len(payload)
	}
	decode := func(payload []byte) janitorJournal {
		t.Helper()
		var decoded janitorJournal
		if err := json.Unmarshal(payload, &decoded); err != nil {
			t.Fatal(err)
		}
		return decoded
	}

	live, archive, ok, err := journal.rotate(withEntries(journal.Entries[2:]), 1<<20)
	if err != nil || !ok {
		t.Fatalf("rotate = ok %t, err %v", ok, err)
	}
	if got := decode(archive).Entries; len(got) != 2 || got[0].InstallationID != 101 || got[1].InstallationID != 102 {
		t.Fatalf("archive = %+v, want only the two oldest entries", got)
	}
	if got := decode(live).Entries; len(got) != 4 || got[0].InstallationID != 103 {
		t.Fatalf("live = %+v, want the four newest entries", got)
	}

	live, archive, ok, err = journal.rotate(1, 1<<20)
	if err != nil || !ok {
		t.Fatalf("rotate past the target = ok %t, err %v", ok, err)
	}
	if got := decode(live).Entries; len(got) != 1 || got[0].InstallationID != 106 {
		t.Fatalf("live = %+v, want only the newest entry", got)
	}
	if got := decode(archive).Entries; len(got) != 5 {
		t.Fatalf("archive holds %d entries, want every older one", len(got))
	}

	if _, _, ok, err := journal.rotate(1, withEntries(journal.Entries[5:])-1); err != nil || ok {
		t.Fatalf("rotate with a newest entry over the bound = ok %t, err %v, want refused", ok, err)
	}
}

func TestEveryRegisteredRemovalReasonIsValid(t *testing.T) {
	t.Parallel()
	for _, r := range AllInstallationRemovalReasons {
		if !r.valid() {
			t.Errorf("registered removal reason %q reports invalid", r)
		}
	}
	if InstallationRemovalReason("").valid() {
		t.Error("zero removal reason reports valid")
	}
}

func TestJanitorJournalRefusesAQuarantineRecordCarryingALogin(t *testing.T) {
	t.Parallel()
	journal := janitorJournal{
		Version: installationJanitorJournalVersion,
		Quarantined: []quarantinedInstallation{{
			RegistrationID: 501, InstallationID: 701,
			RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}},
		Entries: []janitorAuditEntry{},
	}
	payload, err := journal.encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeJanitorJournal(payload); err != nil {
		t.Fatalf("login-free journal refused: %v", err)
	}
	withLogin := strings.Replace(string(payload), `"installation_id": 701,`, `"installation_id": 701, "login": "operator",`, 1)
	if withLogin == string(payload) {
		t.Fatal("fixture did not add a login")
	}
	if _, err := decodeJanitorJournal([]byte(withLogin)); err == nil {
		t.Fatal("journal quarantine record carrying a login decoded")
	}
}
