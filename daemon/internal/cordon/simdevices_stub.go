//go:build !darwin

package cordon

import "errors"

// processes has no way to find a device's processes off macOS, so no
// baseline is taken and no Simulator program starts.
func (systemSimulator) processes() ([]simProcess, error) {
	return nil, errors.New("cordon: the Simulator's processes need macOS")
}
