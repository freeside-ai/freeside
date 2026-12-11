// Command freeside-export is the §5.6 trusted export helper: the static
// binary the ward runs inside its pinned exporter image, in a fresh
// credential-free VM with the agent workspace mounted read-only
// (docs/spikes/workspace-handoff.md, Required backend contract check 6).
// It emits digest-addressed content blobs plus the normalized manifest
// onto the exporter's own root filesystem and exits; the ward collects
// the output via container export of the stopped exporter. All export logic
// lives in internal/export; this command only binds flags to it.
//
// With the "live-read <path> <offset> <limit>" subcommand, the same static
// binary serves the ward's read-only live transcript pull (internal/liveread),
// mounted into the running writer container on a read-only per-run volume so
// nothing in the writer can replace the reader or redirect it through a link.
//
// Build for the exporter image as a static linux/arm64 binary:
//
//	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath ./cmd/freeside-export
package main
