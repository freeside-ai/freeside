package main

import (
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

func acquireAppAuthority(stateDir string) (*publish.AuthorityWriterLock, error) {
	lock, err := publish.AcquireAuthorityWriterLock(stateDir)
	if errors.Is(err, publish.ErrAuthorityWriterLockHeld) {
		return nil, fmt.Errorf("%w; an executing prod or a deputy run is using the App authority: "+
			"pause prod with freesided execution pause, or wait for the deputy run to end", err)
	}
	return lock, err
}
