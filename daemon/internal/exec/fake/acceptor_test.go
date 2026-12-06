package fake_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type acceptor struct {
	seen map[domain.InvocationID][]byte
}

func newAcceptor() *acceptor {
	return &acceptor{seen: make(map[domain.InvocationID][]byte)}
}

func (a *acceptor) accept(t *testing.T, id domain.InvocationID, result any) bool {
	t.Helper()
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("accept %s: marshal: %v", id, err)
	}
	prev, ok := a.seen[id]
	if !ok {
		a.seen[id] = b
		return true
	}
	if !bytes.Equal(prev, b) {
		t.Fatalf("conflicting redelivery for %s:\nfirst: %s\nlater: %s", id, prev, b)
	}
	return false
}
