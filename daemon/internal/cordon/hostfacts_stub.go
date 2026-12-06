//go:build !darwin || !cgo

package cordon

import "errors"

func readHostFacts() (HostFacts, error) {
	return HostFacts{}, errors.New("the launcher's approvals can be read only on macOS with cgo")
}
