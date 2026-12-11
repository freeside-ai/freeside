package claude

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

func TestLiveReadTargetsTheLaunchTranscript(t *testing.T) {
	t.Parallel()
	if runnerio.WriterTranscriptPath != launchTranscriptPath {
		t.Fatalf("ward reads %q, the launcher writes %q", runnerio.WriterTranscriptPath, launchTranscriptPath)
	}
}
