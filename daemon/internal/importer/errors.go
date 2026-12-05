package importer

import "errors"

var (
	ErrManifestUnreadable = errors.New("manifest cannot be read")
	ErrManifestInvalid    = errors.New("manifest failed validation")
	ErrManifestTooLarge   = errors.New("manifest exceeds an import cap")

	ErrEvidenceUnreadable    = errors.New("evidence manifest cannot be read")
	ErrEvidenceInvalid       = errors.New("evidence manifest failed validation")
	ErrEvidenceMediaMismatch = errors.New("evidence blob does not match its declared media type")
	ErrCommitPlanUnreadable  = errors.New("commit plan cannot be read")
	ErrCommitPlanCollision   = errors.New("reserved commit-plan namespace collision")
	ErrUnexpectedChanges     = errors.New("handoff carries changes where none are expected")

	ErrGitPathInjection = errors.New("path smuggles a git-metadata component")
	ErrPathConflict     = errors.New("one path is both a file and a directory")

	ErrHandoffUnreadable = errors.New("handoff content cannot be read")
	ErrMissingBlob       = errors.New("manifest references a blob the handoff does not hold")
	ErrOrphanBlob        = errors.New("handoff holds content the manifest does not reference")
	ErrDigestMismatch    = errors.New("blob content does not match its manifest digest")
	ErrSizeMismatch      = errors.New("blob size does not match its manifest size")
	ErrBlobTooLarge      = errors.New("manifest declares a stored blob beyond the import size cap")

	ErrBaseMismatch    = errors.New("checkout is not at the enforced base commit")
	ErrUnsupportedRepo = errors.New("checkout repository is not supported")
	ErrGitPlumbing     = errors.New("git plumbing failed")
	ErrTreeMismatch    = errors.New("built tree does not match the derived change set")

	ErrInvalidOptions = errors.New("import options are invalid")
)
