package cordon

import "testing"

// Only 1 is normal, so a level the kernel doesn't define withholds.
func TestOnlyOneMemoryPressureLevelIsNormal(t *testing.T) {
	t.Parallel()
	for _, level := range []MemoryPressure{-1, 0, 1, 2, 3, 4} {
		if got, want := level.Normal(), level == 1; got != want {
			t.Errorf("level %d normal = %t, want %t", level, got, want)
		}
	}
}
