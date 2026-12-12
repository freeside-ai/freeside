// Package claudetoken stores enrolled Claude setup tokens in a daemon-owned
// host directory (<state-dir>/claude-tokens/).
//
// File permissions alone do not protect the store from a cordoned launch,
// because cordoned runs execute under the daemon's own user account. The store
// therefore lives inside the daemon's state directory, which cordon.NewConfig
// includes in ProtectedRoots so the existing Seatbelt rule file denies reads
// and writes under it. Open writes a non-secret .probe file inside the store
// directory so cordon.Suite can prove that denial on every pass, whether or
// not any token has been stored.
//
// A cordon denies its own daemon's state directory, the default Freeside roots,
// and the roots named in cordon.protected_roots. Every daemon root on the Mac,
// a deputy's included, now holds tokens in files, so any other instance root
// must be named in cordon.protected_roots (daemon/README.md, Store Instance And
// Project Settings) or the other daemon's cordoned runs can read it.
//
// Each entry is named by the enrollment generation's AuthStoreVolume and
// consists of two mode-0600 files: <name>.token holding the raw setup-token
// bytes and <name>.json holding a strict versioned record with the token's
// SHA-256 digest and any verified volume digests observed when the token was
// copied forward. An auth add generation records the token's digest, whereas
// an auth adopt generation records the whole-volume tree digest, which raw
// token bytes alone cannot reproduce; storing those verified volume digests
// lets Entry.Matches accept both conventions while rejecting stale copies.
//
// Writes stage each file to a .tmp- file in the store directory, sync, and
// rename it into place with the token file first, then read the entry back to
// verify its token digest. Reads open both files with O_NOFOLLOW, require
// owner-only regular files within fixed size bounds, and verify the token
// bytes against the record before returning them.
package claudetoken
