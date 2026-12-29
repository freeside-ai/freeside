package guidancetest

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
)

func Revision(letter string) string { return strings.Repeat(letter, 40) }

func Policy(t testing.TB, base domain.AutomationSnapshot, key ed25519.PublicKey) sg.Policy {
	t.Helper()
	release, err := domain.AutomationDigest(base)
	if err != nil {
		t.Fatal(err)
	}
	c := Export(base.Holder.Scope.Role, "a", "private guidance")
	integration, err := sg.Integration(base.Holder.Scope.Role, c.Files[sg.Manifest])
	if err != nil {
		t.Fatal(err)
	}
	if key == nil {
		key, _, err = ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	return sg.Policy{Holder: base.Holder, OwnerID: 99, RepositoryID: 900, Reviewer: 13, Checks: map[string]int64{"required": 42}, Anchor: Revision("a"), FreshSeconds: 3600, Integration: integration, Release: release, RecoveryKey: key}
}

func Fetch(letter, text string) func(context.Context, sg.Policy, string, string) (sg.Candidate, error) {
	return func(_ context.Context, p sg.Policy, boundary, _ string) (sg.Candidate, error) {
		c := Export(p.Holder.Scope.Role, letter, text)
		if c.History[0].Commit == boundary {
			c.History = c.History[:1]
		}
		return c, nil
	}
}

func Export(role domain.AutomationRole, letter, text string) sg.Candidate {
	merge := func(letter, parent string) sg.Merge {
		return sg.Merge{Commit: Revision(letter), Parent: Revision(parent), Tree: Revision("e"), Head: Revision("d"), Number: 1, ReviewID: 11, Reviewer: 13, Checks: map[string]int64{"required": 4}}
	}
	c := sg.Candidate{History: []sg.Merge{merge("a", "f")}, Files: map[string][]byte{}}
	if letter != "a" {
		c.History = append([]sg.Merge{merge(letter, "a")}, c.History...)
	}
	put := func(name, body string) string {
		c.Files[name] = []byte(body)
		return name + "\t" + contentaddr.Sum([]byte(body))
	}
	manifest := "contract\t1\nskill\t" + string(role) + "\nsource\tfreeasinbird/free-skills\nlicense\tCC-BY-SA-4.0\ncompatibility\t1\nfact\tstate\tCurrent state\noperation\tinspect\tRead evidence\n"
	manifest += "guidance\tread\t" + put("export/guidance/read.md", text+"\n") + "\n"
	manifest += "guidance\tmore\t" + put("export/guidance/more.md", "See [guidance](read.md).\n") + "\nview\tread\tSKILL.md\tread\n"
	put("SKILL.md", "Standalone\n<!-- behavior-export:begin read -->\n\n"+text+"\n\n<!-- behavior-export:end read -->\n")
	count := 1
	if role == domain.MergeCleanup {
		count = 3
	}
	for i := range count {
		id := fmt.Sprintf("judge%d", i)
		manifest += "evaluator\t" + id + "\t1\t" + put("export/evaluators/"+id+".awk", "BEGIN { print \"decision\\tinspect\" }\n") + "\tstate\n"
		manifest += "vector\tok-" + id + "\t" + id + "\t0\t" + put("export/vectors/good.tsv", "state\tready\n") + "\t" + put("export/vectors/result.tsv", "decision\tinspect\noperation\tinspect\n") + "\n"
		manifest += "vector\tbad-" + id + "\t" + id + "\t3\t" + put("export/vectors/bad.tsv", "") + "\t" + put("export/vectors/error.tsv", "decision\tinvalid-facts\n") + "\n"
	}
	c.Files[sg.Manifest] = []byte(manifest)
	return c
}
