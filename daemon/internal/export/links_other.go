//go:build !unix

package export

import "io/fs"

func linkCount(fs.FileInfo) (uint64, bool) { return 0, false }
