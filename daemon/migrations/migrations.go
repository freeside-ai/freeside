package migrations

import "embed"

//go:embed *.sql squashed_history.txt
var FS embed.FS
