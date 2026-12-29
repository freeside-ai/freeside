package landreadiness

import (
	"strings"
	"testing"
)

func TestInput(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	f := Facts{
		BaseBranch: "main", DefaultBranch: "main", Labels: []string{"approved"}, ApprovalLabel: "approved", HandBackLabel: "needs-human", Head: head, CreatedAt: "2026-10-01T00:00:00Z", ApproverPermission: "write", Reviewer: "codexbot",
		Timeline: []Event{{"labeled", "2026-10-02T00:00:00Z", "approved", "owner1", "-"}},
		Roles:    []Role{{"owner1", "admin"}}, CIRuns: []Run{{"2026-10-01T01:00:00Z", head}}, OpenThreads: new(uint64), CompletedReviews: []string{head[:7]},
	}
	input, err := f.Encode(nil)
	if err != nil || input.data != vectors(t)[0].input {
		t.Fatalf("v1 ready encoding %q %v", input.data, err)
	}
	f.Timeline = append(f.Timeline, Event{"unlabeled", f.CreatedAt, "a\\b", "owner1", "-"})
	f.CIRuns = nil
	f.CompletedReviews = []string{}
	input, err = f.Encode([]string{head})
	if err != nil || !strings.Contains(input.data, "owner1\\t-\\nunlabeled\\t"+f.CreatedAt+"\\ta\\\\b") ||
		!strings.Contains(input.data, "ci-runs\tunread\nown-pushes\t"+head+"\nopen-threads\t0\ncompleted-reviews\t\n") {
		t.Fatal(input.data, err)
	}
	for _, bad := range []string{"", "a\nb", "a\tb", "a\rb", "\x00", "\x7f", "\xff", strings.Repeat("x", maxBytes)} {
		f.Labels = []string{bad}
		if _, err := f.Encode(nil); err == nil {
			t.Fatal("accepted invalid field")
		}
	}
}

func TestRejectForgedOutput(t *testing.T) {
	t.Parallel()
	ready := vectors(t)[0].output
	for _, bad := range []string{
		"", ready[:len(ready)-1], ready + "needs\troles\n", ready + "decision\tready\n",
		strings.Replace(ready, "land", "rework", 1), strings.Replace(ready, "owner1", "bad\\q", 1),
		strings.Replace(ready, "owner1", "bad\x00", 1), strings.Replace(ready, "owner1", strings.Repeat("a", maxBytes), 1),
		"decision\texcluded\nfilter\t4\nreason\tdraft\ndetail\tx\noperation\thand-back\n",
		"decision\texcluded\nfilter\t4\nreason\thead-not-approved\ndetail\tx\napprover\towner1\n",
		"decision\tundetermined\nreason\tmissing-evidence\nneeds\tsecret\napprover\ta\n",
		"decision\tready\noperation\tland\n", "decision\tinvalid-facts\n",
	} {
		if got, err := parse(bad, 0); err == nil || got != (Advice{}) {
			t.Fatal("usable malformed advice", got)
		}
	}
}
