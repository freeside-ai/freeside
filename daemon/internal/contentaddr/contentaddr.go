package contentaddr

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	prefix = "sha256:"
	hexLen = sha256.Size * 2
)

func Parse(raw string) (hexDigits string, ok bool) {
	s, ok := strings.CutPrefix(raw, prefix)
	if !ok || len(s) != hexLen {
		return "", false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return s, true
}

func Valid(raw string) bool {
	_, ok := Parse(raw)
	return ok
}

func Format(sum []byte) string {
	if len(sum) != sha256.Size {
		panic("contentaddr: sha256 sum must be exactly 32 bytes")
	}
	return prefix + hex.EncodeToString(sum)
}

func Sum(data []byte) string {
	sum := sha256.Sum256(data)
	return Format(sum[:])
}

func Hex(addr string) string {
	hexDigits, _ := Parse(addr)
	return hexDigits
}

func FromHex(hexDigits string) (addr string, ok bool) {
	addr = prefix + hexDigits
	if !Valid(addr) {
		return "", false
	}
	return addr, true
}
