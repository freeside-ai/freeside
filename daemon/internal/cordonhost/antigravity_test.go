package cordonhost

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
)

func TestAntigravityCallCrossesWithItsHomesNameAndABoundedAnswer(t *testing.T) {
	t.Parallel()
	home := cordon.NewAntigravityHome()
	asked := cordon.AntigravityCallRequest{Home: home, Operation: cordon.AntigravityUsage, RequireProof: true}
	for name, tc := range map[string]struct {
		answer cordon.AntigravityAnswer
		err    error
		want   error
	}{
		"an answer":       {answer: cordon.AntigravityAnswer{ExitCode: 1, Stdout: []byte("out"), Truncated: true, SignedOut: true}},
		"no sign-in":      {err: cordon.ErrAntigravitySignedOut, want: cordon.ErrAntigravitySignedOut},
		"an unproved end": {err: &cordon.BlockedError{RunID: "agy-call-X", Err: cordon.ErrRunEndUnproven}, want: cordon.ErrRunEndUnproven},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := serve(t, "build", &fakeServed{
				digest: digestOf("config"),
				antigravity: func(_ context.Context, req cordon.AntigravityCallRequest) (cordon.AntigravityAnswer, error) {
					if req != asked {
						t.Errorf("the host was asked %+v, want %+v", req, asked)
					}
					return tc.answer, tc.err
				},
			})
			got, err := newTestClient(t, s.socket, "build", &countingSeeder{}, &collectingRecorder{}).AntigravityCall(t.Context(), asked)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrProtocol) {
				t.Fatalf("AntigravityCall = %v, want %v", err, tc.want)
			}
			if got.ExitCode != tc.answer.ExitCode || !bytes.Equal(got.Stdout, tc.answer.Stdout) ||
				got.Truncated != tc.answer.Truncated || got.SignedOut != tc.answer.SignedOut {
				t.Fatalf("AntigravityCall = %+v, want %+v", got, tc.answer)
			}
		})
	}
}

func TestAntigravityCallRefusesAWrongAnswer(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]*replyBody{
		"no body":           {},
		"another answer":    {Leftovers: &leftoversBody{}},
		"an answer besides": {Antigravity: &antigravityAnswerBody{}, DeviceHold: &deviceHoldBody{}},
		"an oversized one":  {Antigravity: &antigravityAnswerBody{Stdout: make([]byte, cordon.MaxAntigravityAnswer+1)}},
		"an exit status":    {Antigravity: &antigravityAnswerBody{ExitCode: 256}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, replyingLauncher(t, reply), "build", &countingSeeder{}, &collectingRecorder{})
			_, err := c.AntigravityCall(t.Context(), cordon.AntigravityCallRequest{
				Home: cordon.NewAntigravityHome(), Operation: cordon.AntigravityModels,
			})
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("AntigravityCall = %v, want ErrProtocol", err)
			}
		})
	}
}

func TestAntigravityCallSaysWhenItsAnswerWasLost(t *testing.T) {
	t.Parallel()
	asked := cordon.AntigravityCallRequest{Home: cordon.NewAntigravityHome(), Operation: cordon.AntigravityModels}
	for name, end := range map[string]func(context.CancelFunc, net.Conn){
		"the connection closed": func(_ context.CancelFunc, conn net.Conn) { _ = conn.Close() },
		"the caller gave up":    func(cancel context.CancelFunc, _ net.Conn) { cancel() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := newTestClient(t, launcherThat(t, func(conn net.Conn) { end(cancel, conn) }), "build",
				&countingSeeder{}, &collectingRecorder{})
			if _, err := c.AntigravityCall(ctx, asked); !errors.Is(err, ErrAnswerLost) {
				t.Fatalf("AntigravityCall = %v, want ErrAnswerLost", err)
			}
		})
	}
}
