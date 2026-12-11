package liveread

import (
	"errors"
	"fmt"
	"path"
)

var (
	ErrSymlink     = errors.New("path traverses a symbolic link")
	ErrNotRegular  = errors.New("path is not a regular file")
	ErrUnsupported = errors.New("live-read requires Linux")
)

func validateArgs(filePath string, offset int64, limit int) error {
	if !path.IsAbs(filePath) {
		return fmt.Errorf("path %q must be absolute", filePath)
	}
	if offset < 0 {
		return fmt.Errorf("offset %d must be non-negative", offset)
	}
	if limit <= 0 {
		return fmt.Errorf("limit %d must be positive", limit)
	}
	return nil
}
