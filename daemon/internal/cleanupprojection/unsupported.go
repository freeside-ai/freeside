//go:build !darwin || !arm64 || !cgo

package cleanupprojection

import "context"

func (e evaluator) host() error { return ErrUnsupported }

func (e evaluator) run(context.Context, string, string) (string, int, error) { return "", -1, ErrHeld }
