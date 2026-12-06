package projectimage

import (
	"errors"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

func TestUpkeepMeasuresARecordWithoutEnvironmentAsNeverCurrent(t *testing.T) {
	t.Parallel()
	repo, base, image := newGateRepo(t)
	image.Environment = nil
	tip := repo.commit(map[string]string{"src/index.js": "export default 4;\n"})
	reader, err := verify.OpenCommitReader(t.Context(), "git", repo.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	measured, err := measuredForUpkeep(t.Context(), reader, image)
	if err != nil {
		t.Fatalf("measuredForUpkeep: %v", err)
	}
	if measured.Environment == nil || measured.Environment.PreparationDigest != "" {
		t.Fatalf("measured environment = %+v, want the build commit's manifests and no preparation digest", measured.Environment)
	}
	inputs, err := observeBaseInputs(t.Context(), reader, tip, image.InputLayout())
	if err != nil {
		t.Fatal(err)
	}
	err = measured.AdmissibleAt(inputs, PreparationDigest())
	if !errors.Is(err, domain.ErrProjectImageIncompatible) || !strings.Contains(err.Error(), "preparation sources") {
		t.Fatalf("AdmissibleAt(%s) = %v, want the measured record refused as not current", base, err)
	}
}
