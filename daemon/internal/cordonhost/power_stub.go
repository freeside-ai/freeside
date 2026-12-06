//go:build !darwin || !cgo

package cordonhost

import "errors"

func preventIdleSleep() (func() error, error) {
	return nil, errors.New("a power assertion needs macOS with cgo")
}
