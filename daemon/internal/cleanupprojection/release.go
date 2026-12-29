package cleanupprojection

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance"
)

const (
	Release     domain.Digest = "sha256:2967bc8c23cd9eacd6d0e753a71a21a6a58defcabad63b6e2b3ad2ee74c4f4e3"
	Integration domain.Digest = "sha256:e542551cfa0bfecff1e003a68ea234c23ec6ff089b2b8d5f9db0a7b3f099fdfe"
	Interpreter domain.Digest = "sha256:310e75b917c4d346cecb6ffab9ca88507870242347a6cf0110eef4aa73b6f809"
	maxBytes                  = 1 << 20
	maxLines                  = 1000
	maxUnits                  = 256
	maxTotal                  = 8 << 20
)

var (
	ErrHeld        = errors.New("cleanup projection held")
	ErrUnsupported = errors.New("unsupported cleanup projection host or enclosing sandbox")
)

//go:embed release.json profile.sb testdata/upstream/export/manifest.tsv
//go:embed testdata/upstream/export/evaluators/tracker-units.awk
//go:embed testdata/upstream/export/evaluators/unit-dependencies.awk
//go:embed testdata/upstream/export/evaluators/tracker-refresh.awk
var bundle embed.FS

type descriptor struct {
	Manifest, Integration, Host, Awk, Sandbox, Profile       string
	Bytes, Lines, Units, TotalBytes                          int
	Seconds, TotalSeconds, ResidentBytes, SampleMilliseconds int
}

type evaluator struct {
	descriptor
	profile  string
	programs map[string]string
}

func reviewed() (evaluator, error) {
	var e evaluator
	data, err := bundle.ReadFile("release.json")
	if err != nil || contentaddr.Sum(data) != string(Release) || json.Unmarshal(data, &e.descriptor) != nil ||
		e.Bytes != maxBytes || e.Lines != maxLines || e.TotalBytes != maxTotal || e.Units != maxUnits ||
		e.Awk != contentaddr.Hex(string(Interpreter)) || e.Integration != contentaddr.Hex(string(Integration)) {
		return e, ErrHeld
	}
	profile, err := bundle.ReadFile("profile.sb")
	if err != nil || contentaddr.Hex(contentaddr.Sum(profile)) != e.Profile {
		return e, ErrHeld
	}
	e.profile = string(profile)
	manifest, err := bundle.ReadFile("testdata/upstream/" + skillguidance.Manifest)
	if err != nil || contentaddr.Hex(contentaddr.Sum(manifest)) != e.Manifest {
		return e, ErrHeld
	}
	pin, err := skillguidance.Integration(domain.MergeCleanup, manifest)
	if err != nil || pin != Integration {
		return e, ErrHeld
	}
	e.programs = map[string]string{}
	for row := range strings.SplitSeq(string(manifest), "\n") {
		if !strings.HasPrefix(row, "evaluator\t") {
			continue
		}
		f := strings.Split(row, "\t")
		program, err := bundle.ReadFile("testdata/upstream/" + f[3])
		if err != nil || contentaddr.Sum(program) != f[4] {
			return e, ErrHeld
		}
		e.programs[f[1]] = string(program)
	}
	return e, nil
}

func Project(ctx context.Context, input Input) (Advice, error) {
	e, err := reviewed()
	if err != nil {
		return Advice{}, err
	}
	if err = e.host(); err != nil {
		return Advice{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(e.TotalSeconds)*time.Second)
	defer cancel()
	return e.project(ctx, input)
}
