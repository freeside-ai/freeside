//go:build !darwin

package macverify

const hostSupported = false

func ephemeralPortFirst() (int, error) { return 49152, nil }
