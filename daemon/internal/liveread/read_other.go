//go:build !linux

package liveread

import "io"

func Read(_ io.Writer, filePath string, offset int64, limit int) error {
	if err := validateArgs(filePath, offset, limit); err != nil {
		return err
	}
	return ErrUnsupported
}
