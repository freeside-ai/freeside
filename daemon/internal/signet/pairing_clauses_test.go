package signet_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
)

func TestMintPairingCodeNeverLogsThePlaintext(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	var logs bytes.Buffer
	service := signet.NewService(f.store,
		signet.WithPairingKey(testPairingKey),
		signet.WithHostFacts(testHostFacts),
		signet.WithClock(func() time.Time { return *f.now }),
		signet.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))),
	)
	plaintext, _, err := service.MintPairingCode(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), plaintext) {
		t.Errorf("minting logged the plaintext code: %s", logs.String())
	}
}
