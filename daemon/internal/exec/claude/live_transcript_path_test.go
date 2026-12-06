package claude

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func TestLiveReadTargetsTheLaunchTranscript(t *testing.T) {
	t.Parallel()
	if ward.WriterTranscriptPath != launchTranscriptPath {
		t.Fatalf("ward reads %q, the launcher writes %q", ward.WriterTranscriptPath, launchTranscriptPath)
	}
}
