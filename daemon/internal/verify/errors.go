package verify

import "errors"

var (
	ErrRecipeInvalid        = errors.New("recipe failed validation")
	ErrRecipeUnreadable     = errors.New("trusted recipe cannot be read")
	ErrCommitFileUnreadable = errors.New("file at commit is not a regular blob within the size limit")

	ErrGitPlumbing       = errors.New("git plumbing failed")
	ErrUnsupportedRepo   = errors.New("checkout repository is not supported")
	ErrHeadMismatch      = errors.New("checkout does not hold the requested candidate head")
	ErrBaseMismatch      = errors.New("checkout does not hold the enforced base commit")
	ErrEvaluatedMismatch = errors.New("evaluated commit is not the merge of the head into the base")
	ErrWorkspaceMismatch = errors.New("materialized workspace does not match the head tree")
	ErrMalformedTree     = errors.New("head tree is malformed")

	ErrInvalidOptions     = errors.New("verify options are invalid")
	ErrSymlinkEntrypoint  = errors.New("recipe command entrypoint is a symlink")
	ErrRoomUnavailable    = errors.New("recipe names an execution class with no room")
	ErrHistoryUnavailable = errors.New("candidate history cannot be given to a recipe command")
)
