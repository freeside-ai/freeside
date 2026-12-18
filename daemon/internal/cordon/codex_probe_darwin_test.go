package cordon

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCodexRulesKeepTheAccessSnapshotFromEveryProcess(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	b := f.backend(t)
	if err := b.proveCodexRules(t.Context()); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(f.cfg.RunsRoot)
	if err != nil || len(left) != 0 {
		t.Fatalf("the probe left %v, %v", left, err)
	}
}

func TestCodexProbeFailsWhenARuleIsMissing(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	for name, c := range map[string]struct {
		check  string
		weaken func([]byte) []byte
	}{
		"any process reads the snapshot": {"read ", func(rules []byte) []byte {
			return bytes.Replace(rules, []byte("(deny file-write* file-write-unlink\n  (literal"),
				[]byte("(allow file-read* file-read-data file-read-xattr (regex \"/given/auth[.]json$\"))\n(deny file-write* file-write-unlink\n  (literal"), 1)
		}},
		"the run replaces its own configuration": {"create ", func(rules []byte) []byte {
			return dropRule(rules, "(deny file-write* file-write-unlink\n  (literal ")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			own := f
			own.cfg.RunsRoot += strings.ReplaceAll(strings.ToLower(name), " ", "-")
			b := own.backend(t)
			err := b.proveCodexRulesUnder(t.Context(), func(rules []byte) []byte {
				weakened := c.weaken(bytes.Clone(rules))
				if bytes.Equal(weakened, rules) {
					t.Error("the case changed no rule")
				}
				return weakened
			})
			var failed *ConformanceFailure
			if !errors.As(err, &failed) || !strings.HasPrefix(failed.Check, c.check) {
				t.Fatalf("the probe = %v, want a failed check of %q", err, c.check)
			}
		})
	}
}
