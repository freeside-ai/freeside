// Package export is the gauntlet's trusted export helper (§5.6): given a
// read-only workspace mount, it writes digest-addressed content blobs and a
// normalized manifest onto its own root filesystem, optionally lifting the
// reserved commit plan as one opaque capped member. It never executes
// workspace content and parses only workspace .gitignore files, read as a
// capped hint that only orders blob budgets and never excludes an entry
// (ignore.go). It ships inside the ward's pinned exporter image; the ward
// collects its output via container export of the stopped exporter for the
// hostile importer to consume.
//
// The manifest+blob layout is a versioned gauntlet-internal wire contract
// (ManifestVersion). The helper normalizes only regular files; every
// non-regular entry (symlink, submodule pointer, special file, unusual mode,
// workspace .git, non-UTF-8 name) is recorded faithfully for the importer's
// publish-blocking enforcement and never dropped. Policy enforcement (base
// SHA, allowlists, size limits, control-plane restrictions) belongs to the
// importer.
//
// Layout, by concept:
//
//   - manifest.go        schema v1 types, EntryKind enum, Validate, Encode
//   - errors.go          sentinel validation errors (wrapped with %w)
//   - walk.go            read-only workspace walk and entry classification
//   - blob.go            digest-addressed blob writing
//   - links.go, links_unix.go, links_other.go opt-in refusal of hard-linked
//     files when reading with a host account's access
//   - ignore.go          .gitignore hint spending blob budgets on unignored
//     files first
//   - commit_plan.go     opaque reserved-path lift
//   - evidence.go        evidence-channel schema v1, producer classes, head
//     binding, and Validate
//   - evidence_source.go reserved workspace evidence subtree, agent descriptor,
//     and launcher-declared sources
//   - evidence_emit.go   descriptor intake, symlink-safe capped source
//     resolution, and evidence.json plus blob emission
//   - export.go          Export orchestrator called by the helper binary
//   - helper.go          helper binary's contracted path, mounts, and
//     fixed argv
//
// See docs/plan.md §5.6 (the gauntlet), §5.7/§5.8 (why non-regular and
// control-plane changes are publish-blocking downstream), and
// docs/spikes/workspace-handoff.md (Required backend contract check 6).
package export
