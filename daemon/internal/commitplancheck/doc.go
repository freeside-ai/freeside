// Package commitplancheck implements the `freeside-commit-plan` command and
// `freesided commit-plan` verb: a convenience check that exports a writer's
// workspace into a temporary directory and runs the importer's own commit-plan
// check against the seeded base commit.
//
// This package grants no authority and is not on the Tier A list. The importer
// (daemon/internal/importer.Import) remains the sole authority at handoff and
// still verifies every commit plan as untrusted data.
package commitplancheck
