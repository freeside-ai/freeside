package publish

import (
	"errors"
	"fmt"
	"time"
)

const (
	installationTokenLifetime = time.Hour
	installationTokenSkew     = jwtLifetime
)

var ErrTokenExpiry = errors.New("installation token expiry is not the expected bounded lifetime")

func checkInstallationTokenExpiry(raw Secret, now time.Time) (time.Time, error) {
	if raw.Reveal() == "" {
		return time.Time{}, fmt.Errorf("%w: response carries no expiry", ErrTokenExpiry)
	}
	expiresAt, err := time.Parse(time.RFC3339, raw.Reveal())
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: response expiry is unparsable", ErrTokenExpiry)
	}
	if !expiresAt.After(now) {
		return time.Time{}, fmt.Errorf("%w: response expiry is not in the future", ErrTokenExpiry)
	}
	if bound := now.Add(installationTokenLifetime + installationTokenSkew); expiresAt.After(bound) {
		return time.Time{}, fmt.Errorf("%w: response expiry is more than %s away",
			ErrTokenExpiry, installationTokenLifetime+installationTokenSkew)
	}
	return expiresAt.UTC(), nil
}
