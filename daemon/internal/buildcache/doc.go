// Package buildcache stores warm build caches that were built from merged
// code, and unpacks a private copy of one for a verification command or a
// ward writer.
//
// A cache is a Go build cache and a golangci-lint cache, taken from a ward
// room that started cold and ran the approved recipe on a default-branch
// tip. The engine builds (engine/build_cache_upkeep.go) and chooses
// (engine/build_cache_choice.go) caches; this package only seals, stores,
// unpacks, and removes them.
//
// # What a Stored Cache Binds
//
// A cache is a directory of the store holding two files: cache.tar, and
// record.json, which names the repository, the commit, the project image
// and its toolchain digest, and the archive's length and SHA-256. The
// directory's name, which is the cache's digest, is the SHA-256 of
// record.json's bytes. So a record edited after sealing no longer matches
// its directory and is never listed, and an archive edited after sealing
// no longer matches its record and is refused while it is unpacked.
//
// # What Crosses the Boundary
//
// Both directions cross between host files and files a room wrote:
//
//   - Sealing reads a directory a room wrote. It takes only the two cache
//     directories, admits only regular files and directories, never follows
//     a link, and bounds the entries, the bytes, and the depth.
//   - Unpacking writes a directory a room will write. It creates the
//     directory itself, so a room gets a copy and never the stored bytes,
//     and it removes that copy unless the whole archive matched.
//
// # Test Results
//
// Go keeps test results in the build cache and reuses them. Sealing leaves
// out each test's list of the inputs it read (without which Go looks no
// result up), each coverage profile, and the inputs fuzzing found. Every
// unpacked copy also carries Go's own test expiry mark (go clean -testcache
// writes it), set to the last time an entry can carry. The mark alone isn't
// enough: Go merges a stored coverage profile before it looks at the mark,
// and keeps a result stored at it.
//
// # Removal
//
// The store removes a cache by renaming its directory to a name only the
// store gives, then removing the two files a cache holds and the directory.
// A directory that holds anything else, except for the file macOS writes into
// a directory it shows, stays whole. So does one whose record can't be read,
// since nothing then shows the store wrote it. A symlink, a file, and any
// other name under the store's directory are never touched.
package buildcache
