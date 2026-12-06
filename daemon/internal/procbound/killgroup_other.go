//go:build !darwin

package procbound

func groupOnlyZombies(int) (bool, error) {
	return false, nil
}
