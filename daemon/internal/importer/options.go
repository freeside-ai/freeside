package importer

import (
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const (
	DefaultMaxManifestBytes      = 256 << 20
	DefaultMaxEntries            = 1_000_000
	DefaultMaxBlobBytes          = 100 << 20
	DefaultMaxTotalBytes         = 1 << 30
	DefaultSecretMaxScan         = 1 << 20
	DefaultMaxPathBytes          = 4096
	DefaultMaxPathDepth          = 256
	DefaultMaxCommitPlanGroups   = 100
	DefaultMaxCommitMessageBytes = 8 << 10
)

const (
	DefaultAuthorName    = "freeside-daemon"
	DefaultAuthorEmail   = "daemon@freeside.invalid"
	DefaultCommitMessage = "freeside: gauntlet import"
)

type Options struct {
	BaseSHA            string
	ImportRef          string
	CommitMessage      string
	AuthorName         string
	AuthorEmail        string
	CommitDate         time.Time
	Now                time.Time
	GitPath            string
	ExpectNoChanges    bool
	Policy             Policy
	constructionHook   func(group int) error
	beforeRefUpdate    func() error
	planValidationHook func() error
}

type Policy struct {
	CommitPlan                       domain.CommitPlanMode
	MessageRuleset                   domain.MessageRuleset
	CandidateAutomationChanges       domain.AutomationChangePolicy `json:",omitempty"`
	FindingProfile                   *FindingProfile               `json:",omitempty"`
	Allowlist                        []string
	ExtraAutomationControlPatterns   []string
	ExtraReviewerInstructionPatterns []string
	ExtraGitMetadataPatterns         []string
	ExtraVerificationRecipePatterns  []string
	ExtraPromptsPolicyPatterns       []string
	ExtraEgressTrustPatterns         []string
	ExtraMaterialityRulesPatterns    []string
	MaxManifestBytes                 int64
	MaxEntries                       int
	MaxBlobBytes                     int64
	MaxTotalBytes                    int64
	MaxEvidenceBlobBytes             int64
	MaxEvidenceTotalBytes            int64
	SecretMaxScanBytes               int64
	MaxPathBytes                     int64
	MaxPathDepth                     int
	MaxCommitPlanBytes               int64
	MaxCommitPlanGroups              int
	MaxCommitMessageBytes            int
	dirBatch                         int
}

func (o Options) withDefaults() Options {
	if o.CommitMessage == "" {
		o.CommitMessage = DefaultCommitMessage
	}
	if o.AuthorName == "" {
		o.AuthorName = DefaultAuthorName
	}
	if o.AuthorEmail == "" {
		o.AuthorEmail = DefaultAuthorEmail
	}
	if o.GitPath == "" {
		o.GitPath = "git"
	}
	o.Policy = o.Policy.withDefaults()
	return o
}

func (o Options) evidenceCreatedAt() time.Time {
	switch {
	case !o.Now.IsZero():
		return o.Now.UTC()
	case !o.CommitDate.IsZero():
		return o.CommitDate.UTC()
	default:
		return time.Now().UTC()
	}
}

func (p Policy) withDefaults() Policy {
	if p.CommitPlan == "" {
		p.CommitPlan = domain.CommitPlanSingleCommit
	}
	if p.MessageRuleset == "" {
		p.MessageRuleset = domain.MessageRulesetGitHub1
	}
	if p.MaxManifestBytes == 0 {
		p.MaxManifestBytes = DefaultMaxManifestBytes
	}
	if p.MaxEntries == 0 {
		p.MaxEntries = DefaultMaxEntries
	}
	if p.MaxBlobBytes == 0 {
		p.MaxBlobBytes = DefaultMaxBlobBytes
	}
	if p.MaxTotalBytes == 0 {
		p.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if p.MaxEvidenceBlobBytes == 0 {
		p.MaxEvidenceBlobBytes = DefaultMaxBlobBytes
	}
	if p.MaxEvidenceTotalBytes == 0 {
		p.MaxEvidenceTotalBytes = DefaultMaxTotalBytes
	}
	if p.SecretMaxScanBytes == 0 {
		p.SecretMaxScanBytes = DefaultSecretMaxScan
	}
	if p.MaxPathBytes == 0 {
		p.MaxPathBytes = DefaultMaxPathBytes
	}
	if p.MaxPathDepth == 0 {
		p.MaxPathDepth = DefaultMaxPathDepth
	}
	if p.MaxCommitPlanBytes == 0 {
		p.MaxCommitPlanBytes = export.DefaultMaxCommitPlanBytes
	}
	if p.MaxCommitPlanGroups == 0 {
		p.MaxCommitPlanGroups = DefaultMaxCommitPlanGroups
	}
	if p.MaxCommitMessageBytes == 0 {
		p.MaxCommitMessageBytes = DefaultMaxCommitMessageBytes
	}
	if p.dirBatch == 0 {
		p.dirBatch = defaultDirBatch
	}
	return p
}

func (o Options) validate() error {
	if !pathfold.ValidSHA1Hex(o.BaseSHA) {
		return fmt.Errorf("base SHA %q is not 40 lowercase hex: %w", o.BaseSHA, ErrInvalidOptions)
	}
	if o.ImportRef != "" && !importRefValid(o.ImportRef) {
		return fmt.Errorf("import ref %q is not a fully qualified safe ref: %w", o.ImportRef, ErrInvalidOptions)
	}
	if o.Policy.MaxManifestBytes < 0 || o.Policy.MaxEntries < 0 ||
		o.Policy.MaxBlobBytes < 0 || o.Policy.MaxTotalBytes < 0 ||
		o.Policy.MaxEvidenceBlobBytes < 0 || o.Policy.MaxEvidenceTotalBytes < 0 ||
		o.Policy.SecretMaxScanBytes < 0 || o.Policy.MaxPathBytes < 0 ||
		o.Policy.MaxPathDepth < 0 || o.Policy.MaxCommitPlanBytes < 0 ||
		o.Policy.MaxCommitPlanGroups < 0 || o.Policy.MaxCommitMessageBytes < 0 {
		return fmt.Errorf("negative policy cap: %w", ErrInvalidOptions)
	}
	switch o.Policy.CommitPlan {
	case "":
	case domain.CommitPlanSingleCommit, domain.CommitPlanPlanPreferred:
	default:
		return fmt.Errorf("commit plan mode %q: %w", o.Policy.CommitPlan, ErrInvalidOptions)
	}
	switch o.Policy.MessageRuleset {
	case "":
	case domain.MessageRulesetGitHub1:
	default:
		return fmt.Errorf("message ruleset %q: %w", o.Policy.MessageRuleset, ErrInvalidOptions)
	}
	switch o.Policy.CandidateAutomationChanges {
	case "":
	case domain.AutomationChangesBlocked, domain.AutomationChangesAdvisory:
	default:
		return fmt.Errorf("candidate automation changes %q: %w", o.Policy.CandidateAutomationChanges, ErrInvalidOptions)
	}
	if fp := o.Policy.FindingProfile; fp != nil && !fp.valid() {
		return fmt.Errorf("finding profile %q: %w", *fp, ErrInvalidOptions)
	}
	for _, group := range [][]string{
		o.Policy.Allowlist,
		o.Policy.ExtraAutomationControlPatterns,
		o.Policy.ExtraReviewerInstructionPatterns,
		o.Policy.ExtraGitMetadataPatterns,
		o.Policy.ExtraVerificationRecipePatterns,
		o.Policy.ExtraPromptsPolicyPatterns,
		o.Policy.ExtraEgressTrustPatterns,
		o.Policy.ExtraMaterialityRulesPatterns,
	} {
		if err := ValidatePathPatterns(group); err != nil {
			return err
		}
	}
	return nil
}

func ValidatePathPatterns(patterns []string) error {
	for _, pattern := range patterns {
		if err := pathfold.ValidGlob(pattern); err != nil {
			return fmt.Errorf(
				"policy pattern %q: %w: %w", pattern, err, ErrInvalidOptions,
			)
		}
	}
	return nil
}
