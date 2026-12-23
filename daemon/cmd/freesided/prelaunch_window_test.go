package main

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var prelaunchWindowChecks = []string{
	prelaunchWindowCredentialExpiry, prelaunchWindowUsage,
}

var prelaunchTestUntil = prelaunchTestNow.Add(8 * time.Hour)

func (f *prelaunchFixture) windowArgs(extra ...string) []string {
	return f.args(append([]string{"-no-live", "-until", prelaunchTestUntil.Format(time.RFC3339)}, extra...)...)
}

func TestPrelaunchWindowRunsOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	record, body, stderr, err := f.run(t, f.windowArgs())
	if err != nil {
		t.Fatalf("prelaunch -until: %v\nstderr=%s\n%s", err, stderr, body)
	}
	if record.Until == nil || !record.Until.Equal(prelaunchTestUntil) {
		t.Fatalf("until = %v, want %s", record.Until, prelaunchTestUntil)
	}
	for _, name := range prelaunchWindowChecks {
		if got := findPrelaunchCheck(record, prelaunchGroupWindow, name).Status; got != compositionPassed {
			t.Fatalf("window %s = %q, want passed under -no-live\n%s", name, got, body)
		}
	}
	if evidence := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowCredentialExpiry).Evidence; !strings.Contains(
		evidence, "not yet enrolled, which the deputy's start does from the lineup: claude-main/claude_code") {
		t.Fatalf("credential_expiry evidence %q, want the lineup's enrollments named not yet enrolled", evidence)
	}

	record, body, _, err = f.run(t, f.args("-no-live"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(`"until"`)) || bytes.Contains(body, []byte(`"window"`)) {
		t.Fatalf("a record without -until carries the window:\n%s", body)
	}
}

func TestPrelaunchWindowCredentialExpiry(t *testing.T) {
	t.Parallel()
	f := newPrelaunchFixture(t)
	tree := loadAgentTreeAt(t, f.load(t))
	if err := os.Remove(f.adopt.storePath); err != nil {
		t.Fatal(err)
	}
	const codex = domain.ClientEnrollmentID("codex-review/codex_cli")
	f.adopt.withStore(t, func(st *store.Store) {
		var expiry time.Time
		if err := st.Read(t.Context(), func(tx *store.ReadTx) error {
			generation, err := tx.CurrentEnrollmentGeneration(t.Context(), codex)
			if err == nil {
				expiry = *generation.TokenExpiry
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		lineup := prelaunchRunRoles(prelaunchTaskLines{tree: tree}, nil)
		writers := append(slices.Clone(lineup), prelaunchRole{
			label: "implementer", role: domain.RoleImplementer,
			selections: []domain.TaskLineSelection{{EnrollmentID: codex, ModelID: "gpt-6.1-sol"}},
		})
		const budget = time.Hour
		lastAdmission := expiry.Add(-budget - daemoncompose.AgentExpiryMargin)
		before := expiry.Add(-3 * time.Hour)
		for name, tc := range map[string]struct {
			roles      []prelaunchRole
			now, until time.Time
			status     compositionStatus
			want       []string
		}{
			"expires inside the window": {writers, before, expiry.Add(time.Hour), compositionFailed, []string{
				"codex-review/codex_cli expires " + formatPrelaunchTime(expiry),
				"before the window ends " + formatPrelaunchTime(expiry.Add(time.Hour)),
			}},
			"expires within an attempt of the window's end": {writers, before, expiry.Add(-30 * time.Minute), compositionFailed, []string{
				"codex-review/codex_cli expires " + formatPrelaunchTime(expiry) +
					", so implementer admission stops starting runs on it from " + formatPrelaunchTime(lastAdmission),
			}},
			"already past its last admission": {writers, expiry, expiry.Add(time.Hour), compositionFailed, []string{
				"implementer admission stops starting runs on it from the start",
			}},
			"outlives the window by an attempt": {writers, before, lastAdmission, compositionPassed, []string{
				"the earliest, codex-review/codex_cli, expires " + formatPrelaunchTime(expiry) +
					" and is admitted for implementer until " + formatPrelaunchTime(lastAdmission),
				"setup-token enrollments record no expiry: claude-main/claude_code",
			}},
			"a lease-refreshed reviewer": {lineup, before, expiry.Add(time.Hour), compositionPassed, []string{
				"refreshes under its lease, so review admission reads no expiry: codex-review/codex_cli",
			}},
		} {
			var record prelaunchRecord
			checkPrelaunchCredentialExpiry(t.Context(), &record, st, tc.roles, budget,
				prelaunchWindow{now: tc.now, until: tc.until})
			check := findPrelaunchCheck(record, prelaunchGroupWindow, prelaunchWindowCredentialExpiry)
			if check.Status != tc.status {
				t.Errorf("%s: credential_expiry = %+v, want %s", name, check, tc.status)
			}
			for _, want := range tc.want {
				if !strings.Contains(check.Evidence, want) {
					t.Errorf("%s: evidence %q, want %q", name, check.Evidence, want)
				}
			}
		}
	})
}

func TestPrelaunchExpiryRuleTakesTheMarginAloneForAWardlessRole(t *testing.T) {
	t.Parallel()
	const budget = time.Hour
	enrollment := domain.ClientEnrollment{RefreshStrategy: domain.RefreshOnDemand}
	added, margin, checked := prelaunchExpiryRule(domain.RoleTaskNamer, enrollment, budget)
	if added != 0 || margin != daemoncompose.AgentExpiryMargin || !checked {
		t.Errorf("wardless rule = %s, %s, %t; want no added time and the agent margin", added, margin, checked)
	}
	added, margin, checked = prelaunchExpiryRule(domain.RoleImplementer, enrollment, budget)
	if added != budget || margin != daemoncompose.AgentExpiryMargin || !checked {
		t.Errorf("writer rule = %s, %s, %t; want the attempt budget and the agent margin", added, margin, checked)
	}
	added, margin, checked = prelaunchExpiryRule(domain.RoleReviewer,
		domain.ClientEnrollment{RefreshStrategy: domain.RefreshExternal}, budget)
	if added != 0 || margin != 0 || !checked {
		t.Errorf("externally refreshed reviewer rule = %s, %s, %t; want an expiry read with nothing added", added, margin, checked)
	}
}
