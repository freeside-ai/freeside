package cordon

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestAntigravityRulesKeepTheSignInToTheCLI(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	b := f.backend(t)
	if err := b.proveAntigravityRules(t.Context()); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(f.cfg.RunsRoot)
	if err != nil || len(left) != 0 {
		t.Fatalf("the probe left %v, %v", left, err)
	}
}

func TestAntigravityProbeFailsWhenARuleIsMissing(t *testing.T) {
	t.Parallel()
	f := newHostFixture(t)
	for name, c := range map[string]struct {
		check  string
		weaken func([]byte) []byte
	}{
		"any process reads the sign-in": {"command read the sign-in", func(rules []byte) []byte {
			return bytes.Replace(rules, []byte("(deny file-write* file-write-unlink\n  (literal"),
				[]byte("(allow file-read* file-read-data file-read-xattr (regex \"/antigravity-oauth-token$\"))\n(deny file-write* file-write-unlink\n  (literal"), 1)
		}},
		"a command starts the CLI": {"command start the CLI through env", func(rules []byte) []byte {
			return dropRule(rules, "(deny process-exec* (literal ")
		}},
		"the run replaces its own settings": {"create ", func(rules []byte) []byte {
			return dropRule(rules, "(deny file-write* file-write-unlink\n  (literal ")
		}},
		"an ancestor's configuration governs": {"read ", func(rules []byte) []byte {
			return dropRule(rules, "(deny file-read* file-read-data file-read-xattr file-write* file-write-unlink\n  (regex ")
		}},
		"a writer creates its own configuration": {"create ", func(rules []byte) []byte {
			return dropRule(rules, "(deny file-write* file-write-unlink\n  (regex ")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			own := f
			own.cfg.RunsRoot += strings.ReplaceAll(strings.ToLower(name), " ", "-")
			b := own.backend(t)
			err := b.proveRules(t.Context(), func(rules []byte) []byte {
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

func dropRule(rules []byte, start string) []byte {
	at := bytes.LastIndex(rules, []byte(start))
	if at < 0 {
		return rules
	}
	end := bytes.Index(rules[at:], []byte(")\n("))
	if end < 0 {
		end = bytes.Index(rules[at:], []byte(")\n\n"))
	}
	return append(bytes.Clone(rules[:at]), rules[at+end+2:]...)
}
