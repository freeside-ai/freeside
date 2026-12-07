// Package seedfixture loads named development fixtures into an empty store so
// an ephemeral daemon has representative runs, tasks, and attention items to
// serve. Fixtures are Go code rather than data files: most records require
// companion authority records, and every write passes through the store's own
// gates, so seeded rows carry the same trust as daemon-written rows.
//
// The fixture's execution admissions record the attended_dev capability class
// in AdmissionCapabilities. Open any store serving the fixture with an
// attended_dev floor that AdmissionCapabilities satisfies; otherwise the store
// refuses those admissions on write and fails their runs closed on read.
//
// Seed is not atomic: it spans the store's write and internal-write
// transactions, so an error after the first commit leaves a partial fixture
// and the caller must discard the store to reseed. Seeded stages keep display
// names no driver can run, and -seed-fixture requires the driver disabled, so
// every seeded dispatch intent is marked dispatched immediately; otherwise a
// later driver start would execute it.
//
// Fixture instants derive from one fixed base so seeded state and screenshots
// stay stable, except task creation instants and task IDs, which the store
// mints. Run identities mirror app/Sources/FreesideAPI/RunFixtures.swift where
// the store allows it. Repositories are deliberately fake so no seeded PR link
// resolves to a real repository. task_proposal and effect_proposal are omitted
// because their only trusted creation path is a dedicated opener.
package seedfixture
