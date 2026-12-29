package skillguidance_test

import (
	"bytes"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/skillguidance/guidancetest"
)

func TestGuidanceCompatibility(t *testing.T) {
	t.Parallel()
	for _, role := range domain.AllAutomationRoles {
		h := domain.AutomationHolder{Scope: domain.AutomationScope{Project: "p", RepositoryID: 1, Role: role}, OwnerID: 2, Operator: "op", Installation: "machine", Generation: 1, AppID: 4, BotID: 5, AppInstallationID: 6}
		policy := guidancetest.Policy(t, domain.AutomationSnapshot{Holder: h}, nil)
		candidate := func() sg.Candidate { return guidancetest.Export(role, "b", "Advice") }
		advice, err := policy.Verify(candidate(), policy.Anchor)
		if err != nil || !bytes.Equal(advice.Bytes, []byte(`[{"path":"export/guidance/read.md","text":"Advice\n"},{"path":"export/guidance/more.md","text":"See [guidance](read.md).\n"}]`)) {
			t.Fatal(err, string(advice.Bytes))
		}
		for _, bad := range []string{"", "    command", "~~~", "<tag>", "www.example", "[bad](../other)", "[bad](read.md\n)", "[ref]: elsewhere", "control\x00", "\xff", "a@b"} {
			if _, err := policy.Verify(guidancetest.Export(role, "b", bad), policy.Anchor); err == nil {
				t.Fatal("unsafe guidance", bad)
			}
		}
		for _, file := range []string{"export/evaluators/judge0.awk", "export/vectors/result.tsv", "export/vectors/good.tsv"} {
			c := candidate()
			before := contentaddr.Sum(c.Files[file])
			c.Files[file] = append(c.Files[file], []byte("other\n")...)
			c.Files[sg.Manifest] = bytes.ReplaceAll(c.Files[sg.Manifest], []byte(before), []byte(contentaddr.Sum(c.Files[file])))
			if _, err := policy.Verify(c, policy.Anchor); err == nil {
				t.Fatal("self-consistent substitution", file)
			}
		}
		for _, change := range [][2]string{{"CC-BY-SA-4.0", "other"}, {"Current state", "New meaning"}, {"Read evidence", "Write evidence"}, {"\tstate\n", "\tstate,state\n"}, {"read.md", "../read.md"}, {"read.md", "-read.md"}, {"read.md", "more.md"}, {"contract\t1", "contract\t1\ncontract\t1"}, {"contract", "unknown"}, {"compatibility\t1", "compatibility\t2"}, {"operation\tinspect", "operation\twrite\tExpand\noperation\tinspect"}} {
			c := candidate()
			c.Files[sg.Manifest] = bytes.ReplaceAll(c.Files[sg.Manifest], []byte(change[0]), []byte(change[1]))
			if _, err := policy.Verify(c, policy.Anchor); err == nil {
				t.Fatal("accepted manifest change", change)
			}
		}
		for _, mutate := range []func(sg.Candidate){
			func(c sg.Candidate) { c.Files["export/extra"] = nil },
			func(c sg.Candidate) { delete(c.Files, "export/vectors/bad.tsv") },
			func(c sg.Candidate) { c.Files["SKILL.md"] = bytes.Repeat(c.Files["SKILL.md"], 2) },
			func(c sg.Candidate) { c.Files["export/guidance/read.md"] = []byte("substitution\n") },
			func(c sg.Candidate) { c.History[0].Parent = guidancetest.Revision("c") },
			func(c sg.Candidate) { c.History[1].ReviewID = 0 },
			func(c sg.Candidate) { c.History[0].Checks = nil },
		} {
			c := candidate()
			mutate(c)
			if _, err := policy.Verify(c, policy.Anchor); err == nil {
				t.Fatal("accepted malformed release")
			}
		}
	}
}
