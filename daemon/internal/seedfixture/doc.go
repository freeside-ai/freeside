// Package seedfixture loads named development fixtures into an empty store so
// an ephemeral daemon has representative runs, tasks, and attention items to
// serve (#1503). Fixtures are Go code, not data files: most records are
// accepted only alongside their authority records, and every write goes
// through the store's own gates, so a seeded row is exactly as trusted as one
// the daemon wrote itself.
//
// The fixture's execution admissions record the attended_dev capability class
// in AdmissionCapabilities. A store serving the fixture must be opened with an
// attended_dev floor that snapshot satisfies; without one the store refuses
// the admissions on write and fails their runs closed on read.
//
// Seed is not atomic: a fixture spans the store's write and internal-write
// transactions, so an error after the first commit leaves a partial fixture,
// and the caller must discard the store to reseed. The seeded stages keep
// their display names, so no driver could run them, and -seed-fixture
// requires the driver disabled; every seeded dispatch intent is therefore
// marked dispatched at once, or the first engine a later driver start opens
// would execute it.
//
// Fixture instants derive from one base so seeded state and screenshots stay
// stable; task creation instants and task IDs are the exception, since the
// store mints both. Run identities mirror
// app/Sources/FreesideAPI/RunFixtures.swift where the store allows it. The
// repositories are deliberately not real, so no seeded PR link resolves to
// someone's repository. task_proposal and effect_proposal are not seeded,
// because their only trusted creation path is a dedicated opener.
package seedfixture
