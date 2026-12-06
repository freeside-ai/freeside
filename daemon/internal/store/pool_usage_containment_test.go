package store

import (
	"go/ast"
	"slices"
	"strings"
	"testing"
)

var poolUsageReaders = map[string]bool{
	"GetPoolUsageObservation":           true,
	"ListPoolUsageObservations":         true,
	"ListPoolUsageObservationSnapshots": true,
	"ExhaustedMarks":                    true,
	"ExhaustedMarksForModel":            true,
	"RecordedExhaustedMarks":            true,
	"WindowsForModel":                   true,
}

var poolUsageReaderFiles = []string{
	"internal/domain/pool_usage_observation.go",
	"internal/store/pool_usage_observation.go",
	"internal/usagecollect/",
	"cmd/freesided/auth_usage.go",
	"cmd/freesided/auth_seed.go",
	"internal/signet/usage.go",
	"internal/engine/quota_park.go",
	"internal/engine/router.go",
	"cmd/freesided/prelaunch_window.go",
}

func TestOnlyAllowlistedFilesReadPoolUsageObservations(t *testing.T) {
	t.Parallel()
	parsed, err := daemonSources()
	if err != nil {
		t.Fatal(err)
	}
	inspected := 0
	for _, source := range parsed.sources {
		if slices.ContainsFunc(poolUsageReaderFiles, func(allowed string) bool {
			return source.rel == allowed || strings.HasSuffix(allowed, "/") && strings.HasPrefix(source.rel, allowed)
		}) {
			continue
		}
		inspected++
		ast.Inspect(source.file, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && poolUsageReaders[identifier.Name] {
				t.Errorf("%s references the pool usage record reader %s", source.rel, identifier.Name)
			}
			return true
		})
	}
	if inspected < 500 {
		t.Fatalf("inspected %d daemon files", inspected)
	}
}
