//go:build !darwin

package macverify

func NewSystemHost() (Host, error) { return nil, ErrHostUnsupported }
