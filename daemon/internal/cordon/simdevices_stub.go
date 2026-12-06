//go:build !darwin

package cordon

import "errors"

func (systemSimulator) processes() ([]simProcess, error) {
	return nil, errors.New("cordon: the Simulator's processes need macOS")
}
