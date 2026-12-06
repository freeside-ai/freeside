package publish

type StateFormatVersions struct {
	InstallationAuthority      int
	InstallationJanitorJournal int
}

func CurrentStateFormatVersions() StateFormatVersions {
	return StateFormatVersions{
		InstallationAuthority:      installationAuthoritySnapshotVersion,
		InstallationJanitorJournal: installationJanitorJournalVersion,
	}
}
