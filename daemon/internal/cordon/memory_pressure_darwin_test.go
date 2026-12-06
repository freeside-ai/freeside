package cordon

import "testing"

func TestReadMemoryPressure(t *testing.T) {
	t.Parallel()
	level, err := ReadMemoryPressure()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("memory pressure level %d", level)
}
