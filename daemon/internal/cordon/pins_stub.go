//go:build !darwin

package cordon

import (
	"errors"
	"os"
)

func vendorSignature(string, string) func(string) error {
	return func(string) error { return errors.New("checking a vendor signature needs macOS") }
}

func sameChangeTime(os.FileInfo, os.FileInfo) bool { return true }
