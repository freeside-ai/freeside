package stage

import "errors"

var ErrUnsupportedStart = errors.New("claude driver cannot run this start")

var ErrDriverClosed = errors.New("claude driver is closed")

var ErrSeedRetryable = errors.New("claude driver seed is retryable")

var ErrSeedRefused = errors.New("claude driver seed was refused")

var ErrSeedBaseLeftBranch = errors.New("claude driver seed base left its branch")

var ErrRecoveryRetryable = errors.New("claude driver recovery is retryable")
