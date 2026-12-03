//go:build !darwin

package cordon

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	askNoPrograms()
	os.Exit(m.Run())
}
