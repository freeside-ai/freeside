package cordon

import "testing"

// The daemon's account reads the level with no privilege. The test asserts
// no level, since the machine running it may be under pressure.
func TestReadMemoryPressure(t *testing.T) {
	t.Parallel()
	level, err := ReadMemoryPressure()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("memory pressure level %d", level)
}
