package golden_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

func TestAssert(t *testing.T) {
	got := []byte("freeside golden-file harness\nsecond line\n")
	golden.Assert(t, "example", got)
}
