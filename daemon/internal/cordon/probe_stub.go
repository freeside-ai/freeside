//go:build !darwin || !cgo

package cordon

import "errors"

var errProbeUnsupported = errors.New("the cordon probe needs macOS and cgo")

const (
	bootstrapNotPrivileged  = 1100
	bootstrapUnknownService = 1102
)

func sandboxDeniesOperation(string) (bool, error) { return false, errProbeUnsupported }

func sandboxDeniesService(string) (bool, error) { return false, errProbeUnsupported }

func sandboxDeniesPreference(string) (bool, error) { return false, errProbeUnsupported }

func lookUpService(string) int { return -1 }

func processStart(int) (int64, error) { return 0, errProbeUnsupported }
