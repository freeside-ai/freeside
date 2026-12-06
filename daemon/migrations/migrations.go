package migrations

import "embed"

// FS holds the migration files and the squashed history. The store consumes
// it via Migrate; tests substitute an fstest.MapFS to exercise failure paths
// without checking in broken SQL.
//
//go:embed *.sql squashed_history.txt
var FS embed.FS
