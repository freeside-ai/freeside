package export

import (
	"fmt"
	"io/fs"
)

func (o Options) checkLinks(p string, info fs.FileInfo) error {
	if !o.RefuseLinkedFiles {
		return nil
	}
	n, ok := linkCount(info)
	if !ok {
		return fmt.Errorf("file %q: link count unavailable: %w", p, ErrLinkedFile)
	}
	if n > 1 {
		return fmt.Errorf("file %q has %d links: %w", p, n, ErrLinkedFile)
	}
	return nil
}
