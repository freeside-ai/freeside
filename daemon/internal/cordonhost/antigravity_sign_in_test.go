package cordonhost

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAntigravitySignInNeedsAnOperatorAtTheConsole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		args func(root string) []string
		want int
	}{
		"no control root":  {func(string) []string { return []string{"-agy-cli", "/agy"} }, 2},
		"no CLI":           {func(root string) []string { return []string{"-control-root", root} }, 2},
		"a stray argument": {func(root string) []string { return []string{"-control-root", root, "-agy-cli", "/agy", "extra"} }, 2},
		"no terminal":      {func(root string) []string { return []string{"-control-root", root, "-agy-cli", "/agy"} }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "control")
			output, err := os.Create(filepath.Join(t.TempDir(), "output"))
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close() //nolint:errcheck // a test's scratch file
			if got := runAntigravitySignIn(t.Context(), tc.args(root), output, output, output); got != tc.want {
				t.Fatalf("exit = %d, want %d", got, tc.want)
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				t.Fatalf("a refused sign-in touched the control root: %v", err)
			}
		})
	}
}
