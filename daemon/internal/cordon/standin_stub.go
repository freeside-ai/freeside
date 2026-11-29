//go:build !darwin || !cgo

package cordon

import (
	"fmt"
	"image"
	"io"
	"os"
)

// RunStandIn shows no window off macOS with cgo, where no launch runs.
func RunStandIn([]string, io.Reader) int {
	fmt.Fprintln(os.Stderr, "freesided cordon stand-in:", errProbeUnsupported)
	return 1
}

type systemDesktop struct{}

func (systemDesktop) capture(uint32) (image.Image, error) { return nil, errProbeUnsupported }
func (systemDesktop) click(int, int) error                { return errProbeUnsupported }
func (systemDesktop) typeText(string) error               { return errProbeUnsupported }
