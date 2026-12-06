//go:build !darwin

package macverify

import "fmt"

func uidOwnsProcess(uid int) (bool, error) {
	return false, fmt.Errorf("%w: cannot list processes of uid %d", ErrHostUnsupported, uid)
}
