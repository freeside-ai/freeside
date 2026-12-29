//go:build darwin && arm64 && cgo

package landreadiness

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestPilot(t *testing.T) {
	t.Parallel()
	if os.Getenv("DAEMON_TEST_SANDBOX") != "0" {
		t.Skip("requires unenclosed pilot")
	}
	if !host() {
		t.Fatal("unknown pilot")
	}
	for _, v := range vectors(t) {
		out, status, err := run(t.Context(), v.input)
		if err != nil || status != v.status || out != v.output {
			t.Fatalf("%s: exit %d, error %v, output %q", v.name, status, err, out)
		}
	}
	t.Log("38 vectors matched")
	ready, err := (Input{vectors(t)[0].input}).Evaluate(t.Context())
	if err != nil || ready.Decision != Ready {
		t.Fatal(ready, err)
	}
	t.Run("denials", probe)
	for _, tc := range []struct {
		name, code string
		want       error
	}{
		{"memory", "for(i=0;i<2000000;i++) a[i]=i", errMemory},
		{"hang", "while(1){}", context.DeadlineExceeded},
		{"lines", "for(i=0;i<2000;i++) print i", errOutput},
		{"bytes", "for(i=0;i<200000;i++) printf \"12345678\"", errOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := confined(t.Context(), "BEGIN { "+tc.code+" }\n", "")
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
		})
	}
}
