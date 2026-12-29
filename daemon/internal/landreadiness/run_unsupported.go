//go:build !darwin || !arm64 || !cgo

package landreadiness

import "context"

func run(context.Context, string) (string, int, error) { return "", -1, errHold }
