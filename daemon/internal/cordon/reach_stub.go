//go:build !darwin || !cgo

package cordon

import "errors"

// The routes exist only on macOS with cgo.
var errReachUnsupported = errors.New("the approvals' routes need macOS and cgo")

type systemReach struct{}

func (systemReach) front(int, int) (uint32, error) { return 0, errReachUnsupported }

func (systemReach) capture(reachRoute, reachTarget) (rgb, error) {
	return rgb{}, errReachUnsupported
}

func (systemReach) consent(reachRoute) error { return errReachUnsupported }

func (systemReach) post(reachRoute, reachTarget) error { return errReachUnsupported }
