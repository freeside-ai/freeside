//go:build darwin && cgo

package cordon

import "testing"

func TestHostFactsAreReadable(t *testing.T) {
	t.Parallel()
	facts, err := readHostFacts()
	if err != nil {
		t.Fatalf("readHostFacts: %v", err)
	}
	t.Logf("host facts: %+v", facts)
}
