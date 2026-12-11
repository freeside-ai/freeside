// Package liveread reads a bounded byte range of a regular file without
// following any symbolic link or magic link at any path component.
//
// On Linux, Read disables process dumpability via PR_SET_DUMPABLE before
// opening the target with openat2(RESOLVE_NO_SYMLINKS|RESOLVE_NO_MAGICLINKS)
// and O_NONBLOCK, checks fstat for a regular file, and copies up to limit
// bytes from offset with pread. A missing file produces empty output and no
// error; any symlink component or non-regular file is refused.
package liveread
