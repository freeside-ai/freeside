//go:build !darwin || !cgo

package cordon

import "fmt"

func newHostProcesses() (hostProcesses, error) {
	return nil, fmt.Errorf("%w: the run-end proof needs macOS and cgo", ErrRunEndUnproven)
}
