package publish

import (
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestProposalNoticesResolveOnlyTheirOwnTransientCodes(t *testing.T) {
	t.Parallel()
	n := newProposalNotices("filer/", []string{"waiting", "stalled"}, "cleared", time.Now)
	for id, want := range map[domain.ItemID]struct {
		notice filingNotice
		ok     bool
	}{
		"filer/proposal-a/waiting":   {filingNotice{"proposal-a", "waiting"}, true},
		"filer/proposal-a/waiting/2": {filingNotice{"proposal-a", "waiting"}, true},
		"filer/proposal-b/stalled/3": {filingNotice{"proposal-b", "stalled"}, true},
		"filer/proposal-a/filed":     {},
		"other/proposal-a/waiting":   {},
		"proposal-a/waiting":         {},
	} {
		notice, ok := n.transientNotice(domain.AttentionItem{ID: id})
		if ok != want.ok || notice != want.notice {
			t.Errorf("transientNotice(%q) = %+v, %t; want %+v, %t", id, notice, ok, want.notice, want.ok)
		}
	}
}
