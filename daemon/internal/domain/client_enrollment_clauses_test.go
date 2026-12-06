package domain_test

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestZeroAuthMethodRecordsNeitherExpiryNorDigest(t *testing.T) {
	t.Parallel()
	var zero domain.AuthMethod
	if zero.ExpiryObservable() {
		t.Error("zero method reports an observable expiry")
	}
	if zero.StoreDigested() {
		t.Error("zero method reports a digested store")
	}
}
