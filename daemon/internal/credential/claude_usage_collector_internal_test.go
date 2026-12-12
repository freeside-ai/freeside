package credential

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/exec"
)

func TestClaudeFableWindowMatchesTheDecoder(t *testing.T) {
	t.Parallel()
	if claudeFableWindow != exec.ClaudeFableWindow {
		t.Fatalf("collector Fable window = %q, decoder's = %q", claudeFableWindow, exec.ClaudeFableWindow)
	}
}
