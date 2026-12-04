package importer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const testBaseSHA = "0123456789abcdef0123456789abcdef01234567"

func TestOptionsDefaults(t *testing.T) {
	t.Parallel()
	o := Options{BaseSHA: testBaseSHA}.withDefaults()
	if o.CommitMessage != DefaultCommitMessage || o.AuthorName != DefaultAuthorName ||
		o.AuthorEmail != DefaultAuthorEmail || o.GitPath != "git" {
		t.Fatalf("defaults not applied: %+v", o)
	}
	p := o.Policy
	if p.MaxManifestBytes != DefaultMaxManifestBytes || p.MaxEntries != DefaultMaxEntries ||
		p.MaxBlobBytes != DefaultMaxBlobBytes || p.MaxTotalBytes != DefaultMaxTotalBytes ||
		p.SecretMaxScanBytes != DefaultSecretMaxScan || p.MaxPathBytes != DefaultMaxPathBytes ||
		p.MaxPathDepth != DefaultMaxPathDepth || p.CommitPlan != domain.CommitPlanSingleCommit ||
		p.MessageRuleset != domain.MessageRulesetGitHub1 || p.MaxCommitPlanBytes != export.DefaultMaxCommitPlanBytes ||
		p.MaxCommitPlanGroups != DefaultMaxCommitPlanGroups || p.MaxCommitMessageBytes != DefaultMaxCommitMessageBytes {
		t.Fatalf("policy defaults not applied: %+v", p)
	}
}

func profilePtr(p FindingProfile) *FindingProfile { return &p }

func TestOptionsValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts Options
		ok   bool
	}{
		{"valid", Options{BaseSHA: testBaseSHA}, true},
		{"valid with ref", Options{BaseSHA: testBaseSHA, ImportRef: "refs/freeside/imports/x"}, true},
		{"missing base", Options{}, false},
		{"short base", Options{BaseSHA: "abc123"}, false},
		{"uppercase base", Options{BaseSHA: strings.ToUpper(testBaseSHA)}, false},
		{"non-hex base", Options{BaseSHA: strings.Repeat("g", 40)}, false},
		{"unqualified ref", Options{BaseSHA: testBaseSHA, ImportRef: "main"}, false},
		{"negative cap", Options{BaseSHA: testBaseSHA, Policy: Policy{MaxEntries: -1}}, false},
		{"invalid commit plan", Options{BaseSHA: testBaseSHA, Policy: Policy{CommitPlan: "plan_required"}}, false},
		{"block automation stance", Options{BaseSHA: testBaseSHA, Policy: Policy{CandidateAutomationChanges: domain.AutomationChangesBlocked}}, true},
		{"advisory automation stance", Options{BaseSHA: testBaseSHA, Policy: Policy{CandidateAutomationChanges: domain.AutomationChangesAdvisory}}, true},
		{"unknown automation stance", Options{BaseSHA: testBaseSHA, Policy: Policy{CandidateAutomationChanges: "allow"}}, false},
		{"invalid message ruleset", Options{BaseSHA: testBaseSHA, Policy: Policy{MessageRuleset: "github/2"}}, false},
		{"nil finding profile", Options{BaseSHA: testBaseSHA}, true},
		{"specification profile", Options{BaseSHA: testBaseSHA, Policy: Policy{FindingProfile: profilePtr(FindingProfileSpecification)}}, true},
		{"invalid finding profile", Options{BaseSHA: testBaseSHA, Policy: Policy{FindingProfile: profilePtr("loose")}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.opts.validate()
			if tc.ok && err != nil {
				t.Fatalf("validate() = %v, want nil", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidOptions) {
				t.Fatalf("validate() = %v, want %v", err, ErrInvalidOptions)
			}
		})
	}
}

func TestDefaultCapsAcceptWhatTheDefaultExporterEmits(t *testing.T) {
	t.Parallel()
	exp := export.DefaultOptions()
	p := Policy{}.withDefaults()
	if p.MaxBlobBytes != exp.MaxBlobBytes || p.MaxTotalBytes != exp.MaxTotalBlobBytes ||
		p.MaxEntries != exp.MaxEntries || p.MaxEvidenceBlobBytes != exp.MaxEvidenceBlobBytes ||
		p.MaxEvidenceTotalBytes != exp.MaxEvidenceTotalBytes {
		t.Fatalf("importer default caps %+v differ from the exporter defaults %+v", p, exp)
	}
}

func TestNilFindingProfileEncodesAsAnAbsentKey(t *testing.T) {
	t.Parallel()
	absent, err := json.Marshal(Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(absent), "FindingProfile") {
		t.Fatalf("nil FindingProfile encoded a key: %s", absent)
	}
	set, err := json.Marshal(Policy{FindingProfile: profilePtr(FindingProfileSpecification)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(set), `"FindingProfile":"specification"`) {
		t.Fatalf("set FindingProfile missing from encoding: %s", set)
	}
}

func TestEvidenceCreatedAtPrefersNowThenCommitDate(t *testing.T) {
	t.Parallel()
	east := time.FixedZone("east", 5*60*60)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, east)
	commit := time.Date(2025, 6, 7, 8, 9, 10, 0, east)
	if got := (Options{Now: now, CommitDate: commit}).evidenceCreatedAt(); !got.Equal(now) || got.Location() != time.UTC {
		t.Errorf("with Now pinned: %v, want %v in UTC", got, now)
	}
	if got := (Options{CommitDate: commit}).evidenceCreatedAt(); !got.Equal(commit) || got.Location() != time.UTC {
		t.Errorf("with only CommitDate pinned: %v, want %v in UTC", got, commit)
	}
	before := time.Now()
	if got := (Options{}).evidenceCreatedAt(); got.Before(before) || got.Location() != time.UTC {
		t.Errorf("with nothing pinned: %v, want the current time in UTC", got)
	}
}

func TestImportRefValidRefusesSpecialRefCharacters(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{
		"refs/freeside/a b", "refs/freeside/a~1", "refs/freeside/a^", "refs/freeside/a:b",
		"refs/freeside/a?", "refs/freeside/a*", "refs/freeside/a[", "refs/freeside/a\\b", "refs/freeside/a\nb",
	} {
		if importRefValid(ref) {
			t.Errorf("importRefValid(%q) = true, want false", ref)
		}
	}
	if !importRefValid("refs/freeside/imports/x") {
		t.Fatal("plain qualified ref refused")
	}
}
