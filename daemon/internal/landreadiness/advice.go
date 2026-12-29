package landreadiness

import (
	"slices"
	"strings"
)

type Decision string

const (
	Ready        Decision = "ready"
	Excluded     Decision = "excluded"
	Undetermined Decision = "undetermined"
	InvalidFacts Decision = "invalid-facts"
)

var AllDecisions = []Decision{Ready, Excluded, Undetermined, InvalidFacts}

func (d Decision) valid() bool { return slices.Contains(AllDecisions, d) }

type Advice struct {
	Decision Decision
	Reason   string
}

func parse(out string, status int) (Advice, error) {
	if len(out) > maxBytes || !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") > 6 {
		return Advice{}, errHold
	}
	values := map[string]string{}
	var keys []string
	for line := range strings.SplitSeq(out[:len(out)-1], "\n") {
		k, v, ok := strings.Cut(line, "\t")
		if !ok || strings.Contains(k, " ") || !printable(v) || values[k] != "" {
			return Advice{}, errHold
		}
		for i := 0; i < len(v); i++ {
			if v[i] == '\\' {
				i++
				if i == len(v) || !strings.ContainsRune("tnr\\", rune(v[i])) {
					return Advice{}, errHold
				}
			}
		}
		keys = append(keys, k)
		values[k] = v
	}
	shape := strings.Join(keys, " ")
	a := Advice{Decision(values["decision"]), values["reason"]}
	if !a.Decision.valid() || (a.Decision == InvalidFacts && status != 3) || (a.Decision != InvalidFacts && status != 0) {
		return Advice{}, errHold
	}
	switch a.Decision {
	case InvalidFacts:
		if shape == "decision" {
			return a, nil
		}
	case Ready:
		if shape == "decision approved-at approver operation" && timestamp(values["approved-at"]) && values["operation"] == "land" {
			return a, nil
		}
	case Undetermined:
		want := "decision reason needs"
		need := values["needs"]
		if need != "timeline" {
			want += " approver"
		}
		if shape == want && a.Reason == "missing-evidence" && slices.Contains([]string{"timeline", "roles", "ci-runs", "open-threads", "completed-reviews"}, need) {
			return a, nil
		}
	case Excluded:
		filter := map[string]string{
			"draft": "1", "not-default-base": "2",
			"no-approval-label": "3", "handed-back": "3", "no-approval-event": "3", "approver-below-permission": "3",
			"foreign-force-push": "4", "approved-head-unknown": "4", "head-not-approved": "4",
			"unresolved-threads": "5", "review-incomplete": "6", "fork-head": "7",
		}[a.Reason]
		want := "decision filter reason detail"
		if filter == "4" || filter == "5" || filter == "6" || a.Reason == "approver-below-permission" ||
			(a.Reason != "no-approval-event" && values["approver"] != "") {
			want += " approver"
		}
		if filter == "4" {
			if values["operation"] != "hand-back" {
				return Advice{}, errHold
			}
			want += " operation"
		}
		if shape == want && filter != "" && filter == values["filter"] {
			return a, nil
		}
	}
	return Advice{}, errHold
}
