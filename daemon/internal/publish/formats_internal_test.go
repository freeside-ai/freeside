package publish

import "testing"

func TestCurrentStateFormatVersions(t *testing.T) {
	t.Parallel()
	got := CurrentStateFormatVersions()
	want := StateFormatVersions{
		InstallationAuthority:      installationAuthoritySnapshotVersion,
		InstallationJanitorJournal: installationJanitorJournalVersion,
	}
	if got != want {
		t.Fatalf("CurrentStateFormatVersions() = %+v, want %+v", got, want)
	}
}
