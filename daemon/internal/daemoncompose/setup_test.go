package daemoncompose

import (
	"crypto/rand"
	"crypto/rsa"
	"sync"
	"testing"
)

var sharedSetupTestKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 2048)
})

func setupTestKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := sharedSetupTestKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}
