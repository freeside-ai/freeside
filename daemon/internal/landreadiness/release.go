package landreadiness

import (
	"context"
	_ "embed"
	"errors"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance"
)

const (
	Program     domain.Digest = "sha256:918ef5fde77740fe76bad88bdd84c4ca207878e5eaf0eda970e621fb39de202a"
	Integration domain.Digest = "sha256:233a8f4c14c4c5fac1063306a113c836ac0a333d647cf4649a721e588fea774e"
	Schema      domain.Digest = "sha256:9951a5b8845e362d37ddb43fb914be7f32b04a829530d8eabebf7e1ad667dec6"
	manifestID                = "sha256:1b41c2a3cfecced01343339e56e2d04da19422ddb4ecb168d0a7dff0646db56d"
	profileID                 = "sha256:60da53b557d51a73b95f2c12c74a0bebecc83112ec3bf587dc1df5c826b0c426"
	awkID                     = "sha256:310e75b917c4d346cecb6ffab9ca88507870242347a6cf0110eef4aa73b6f809"
	launcherID                = "sha256:10cf4a46a575e4747d2419cf343800db0d11ae6e6e9b8415998d3d8f336b2a92"
	osBuild                   = "26B131"
	maxBytes                  = 1 << 20
	maxLines                  = 1000
)

//go:embed testdata/release/export/evaluators/readiness.awk
var program string

//go:embed testdata/release/export/manifest.tsv
var manifest []byte

//go:embed readiness.sb
var profile string

var errHold = errors.New("readiness evaluation unavailable")

func Evaluator() domain.Digest {
	return domain.Digest(contentaddr.Sum([]byte(strings.Join([]string{
		string(Program), string(Integration), string(Schema), manifestID, profileID,
		"darwin/arm64", osBuild, "BWK 20200816", awkID, launcherID,
		"LC_ALL=C /usr/bin/awk -f /dev/fd/3", "v1 2s 64MiB stdout=1MiB/1000 stderr=4096",
	}, "\n"))))
}

func verified() bool {
	id, err := skillguidance.Integration(domain.LandApprovedPRs, manifest)
	return err == nil && id == Integration && contentaddr.Sum(manifest) == manifestID &&
		contentaddr.Sum([]byte(program)) == string(Program) && contentaddr.Sum([]byte(profile)) == profileID
}

type Input struct{ data string }

func (i Input) Digest() domain.Digest { return domain.Digest(contentaddr.Sum([]byte(i.data))) }

func (i Input) Evaluate(ctx context.Context) (Advice, error) {
	if !verified() || i.data == "" {
		return Advice{}, errHold
	}
	out, status, err := run(ctx, i.data)
	if err != nil || ctx.Err() != nil {
		return Advice{}, errHold
	}
	return parse(out, status)
}
