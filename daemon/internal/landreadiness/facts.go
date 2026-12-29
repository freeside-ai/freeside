package landreadiness

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

type (
	Event struct{ Kind, At, Label, Actor, Commit string }
	Role  struct{ Login, Permission string }
	Run   struct{ CreatedAt, Head string }
	Facts struct {
		Draft                        bool
		BaseBranch, DefaultBranch    string
		CrossRepository              bool
		Labels                       []string
		ApprovalLabel, HandBackLabel string
		Head, CreatedAt              string
		ApproverPermission, Reviewer string
		Timeline                     []Event
		Roles                        []Role
		CIRuns                       []Run
		OpenThreads                  *uint64
		CompletedReviews             []string
	}
)

func timestamp(s string) bool {
	_, err := time.Parse("2006-01-02T15:04:05Z", s)
	return len(s) == 20 && err == nil
}

func printable(s string) bool {
	return len(s) > 0 && len(s) <= maxBytes && utf8.ValidString(s) &&
		strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

type encoder struct {
	data    strings.Builder
	invalid bool
}

func (e *encoder) field(value string) {
	if e.invalid || len(value) > maxBytes-e.data.Len() || !printable(value) {
		e.invalid = true
		return
	}
	e.data.WriteString(strings.ReplaceAll(value, "\\", "\\\\"))
}

func (e *encoder) row(n int, fields ...string) {
	if n > 0 {
		e.data.WriteString("\\n")
	}
	for j, v := range fields {
		if j > 0 {
			e.data.WriteString("\\t")
		}
		e.field(v)
	}
}

func (f Facts) Encode(ownPushes []string) (Input, error) {
	if !timestamp(f.CreatedAt) || !pathfold.ValidSHA1Hex(f.Head) ||
		!slices.Contains([]string{"write", "maintain", "admin"}, f.ApproverPermission) {
		return Input{}, errHold
	}
	var e encoder
	scalar := func(key, value string) {
		e.data.WriteString(key + "\t")
		e.field(value)
		e.data.WriteByte('\n')
	}
	scalar("draft", strconv.FormatBool(f.Draft))
	scalar("base-branch", f.BaseBranch)
	scalar("default-branch", f.DefaultBranch)
	scalar("cross-repository", strconv.FormatBool(f.CrossRepository))
	e.data.WriteString("labels\t")
	for n, v := range f.Labels {
		e.row(n, v)
		if e.invalid {
			return Input{}, errHold
		}
	}
	e.data.WriteByte('\n')
	scalar("approval-label", f.ApprovalLabel)
	scalar("hand-back-label", f.HandBackLabel)
	scalar("head", f.Head)
	scalar("created-at", f.CreatedAt)
	scalar("approver-permission", f.ApproverPermission)
	scalar("reviewer", f.Reviewer)
	list := func(name string, unread bool) {
		e.data.WriteString(name + "\t")
		if unread {
			e.data.WriteString("unread")
		}
	}
	list("timeline", f.Timeline == nil)
	for n, v := range f.Timeline {
		if !timestamp(v.At) || (v.Commit != "-" && !pathfold.ValidSHA1Hex(v.Commit)) ||
			!slices.Contains([]string{"labeled", "unlabeled", "head_ref_force_pushed"}, v.Kind) {
			return Input{}, errHold
		}
		e.row(n, v.Kind, v.At, v.Label, v.Actor, v.Commit)
		if e.invalid {
			return Input{}, errHold
		}
	}
	list("\nroles", false)
	seen := map[string]bool{}
	for n, v := range f.Roles {
		e.row(n, v.Login, v.Permission)
		if e.invalid || seen[v.Login] || !slices.Contains([]string{"none", "read", "triage", "write", "maintain", "admin"}, v.Permission) {
			return Input{}, errHold
		}
		seen[v.Login] = true
	}
	list("\nci-runs", f.CIRuns == nil)
	for n, v := range f.CIRuns {
		if !timestamp(v.CreatedAt) || !pathfold.ValidSHA1Hex(v.Head) {
			return Input{}, errHold
		}
		e.row(n, v.CreatedAt, v.Head)
		if e.invalid {
			return Input{}, errHold
		}
	}
	list("\nown-pushes", false)
	for n, v := range ownPushes {
		e.row(n, v)
		if e.invalid || !pathfold.ValidSHA1Hex(v) {
			return Input{}, errHold
		}
	}
	threads := "unread"
	if f.OpenThreads != nil {
		threads = strconv.FormatUint(*f.OpenThreads, 10)
	}
	scalar("\nopen-threads", threads)
	list("completed-reviews", f.CompletedReviews == nil)
	for n, v := range f.CompletedReviews {
		e.row(n, v)
		if e.invalid || len(v) < 7 || len(v) > 40 || strings.Trim(v, "0123456789abcdef") != "" {
			return Input{}, errHold
		}
	}
	e.data.WriteByte('\n')
	if e.invalid || e.data.Len() > maxBytes {
		return Input{}, errHold
	}
	return Input{e.data.String()}, nil
}
