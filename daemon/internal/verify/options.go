package verify

import (
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

const (
	DefaultRecipePath         = ".freeside/verify.json"
	DefaultMaxRecipeBytes     = 1 << 20
	DefaultMaxTranscriptBytes = 1 << 20
	DefaultCommandTimeout     = 45 * time.Minute
)

type Options struct {
	HeadSHA         string
	EvaluatedSHA    string
	BaseSHA         string
	InvocationID    domain.InvocationID
	RecipeSource    RecipeSource
	RecipePath      string
	Rooms           map[ExecutionClass]Room
	ScratchParent   string
	ApprovedRecipes map[domain.Digest]bool
	Changes         []importer.Change
	BuildCache      BuildCacheSource
	GitPath         string
	Now             time.Time
	Policy          Policy
	Progress        func(StepProgress)
}

type StepProgress struct {
	Ordinal   int
	StepCount int
	Argv      []string
}

type Policy struct {
	ExtraVerificationControlPatterns []string
	MaxRecipeBytes                   int64
	MaxTranscriptBytes               int64
	CommandTimeout                   time.Duration
}

func (o Options) withDefaults() Options {
	if o.RecipePath == "" {
		o.RecipePath = DefaultRecipePath
	}
	if o.GitPath == "" {
		o.GitPath = "git"
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	o.Now = o.Now.UTC()
	o.Policy = o.Policy.withDefaults()
	return o
}

func (p Policy) withDefaults() Policy {
	if p.MaxRecipeBytes == 0 {
		p.MaxRecipeBytes = DefaultMaxRecipeBytes
	}
	if p.MaxTranscriptBytes == 0 {
		p.MaxTranscriptBytes = DefaultMaxTranscriptBytes
	}
	if p.CommandTimeout == 0 {
		p.CommandTimeout = DefaultCommandTimeout
	}
	return p
}

func (o Options) validate() error {
	if !pathfold.ValidSHA1Hex(o.HeadSHA) {
		return fmt.Errorf("head SHA %q is not 40 lowercase hex: %w", o.HeadSHA, ErrInvalidOptions)
	}
	if !pathfold.ValidSHA1Hex(o.BaseSHA) {
		return fmt.Errorf("base SHA %q is not 40 lowercase hex: %w", o.BaseSHA, ErrInvalidOptions)
	}
	if o.EvaluatedSHA != "" {
		if !pathfold.ValidSHA1Hex(o.EvaluatedSHA) {
			return fmt.Errorf("evaluated SHA %q is not 40 lowercase hex: %w", o.EvaluatedSHA, ErrInvalidOptions)
		}
		if o.EvaluatedSHA == o.HeadSHA || o.EvaluatedSHA == o.BaseSHA {
			return fmt.Errorf("evaluated SHA %s repeats the head or the base: %w", o.EvaluatedSHA, ErrInvalidOptions)
		}
	}
	if o.InvocationID == "" {
		return fmt.Errorf("invocation id is empty: %w", ErrInvalidOptions)
	}
	if !o.RecipeSource.valid() {
		return fmt.Errorf("recipe source is unset: %w", ErrInvalidOptions)
	}
	if err := validScratchParent(o.ScratchParent); err != nil {
		return fmt.Errorf("scratch parent: %w: %w", err, ErrInvalidOptions)
	}
	if len(o.Rooms) == 0 {
		return fmt.Errorf("no rooms supplied: %w", ErrInvalidOptions)
	}
	for class, room := range o.Rooms {
		if !class.valid() {
			return fmt.Errorf("room for unknown execution class %q: %w", class, ErrInvalidOptions)
		}
		if room == nil {
			return fmt.Errorf("room for execution class %q is nil: %w", class, ErrInvalidOptions)
		}
	}
	if err := validRecipePath(o.RecipePath); err != nil {
		return fmt.Errorf("recipe path %q: %w: %w", o.RecipePath, err, ErrInvalidOptions)
	}
	if o.Policy.MaxRecipeBytes < 0 || o.Policy.MaxTranscriptBytes < 0 || o.Policy.CommandTimeout < 0 {
		return fmt.Errorf("negative policy cap: %w", ErrInvalidOptions)
	}
	for _, pat := range o.Policy.ExtraVerificationControlPatterns {
		if err := pathfold.ValidGlob(pat); err != nil {
			return fmt.Errorf("policy pattern %q: %w: %w", pat, err, ErrInvalidOptions)
		}
	}
	return nil
}

func (o Options) treeSHA() string {
	if o.EvaluatedSHA != "" {
		return o.EvaluatedSHA
	}
	return o.HeadSHA
}

func validRecipePath(p string) error {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, `:\*?[]`) {
		return fmt.Errorf("must be a relative slash path without colon, backslash, or glob metacharacters")
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("component %q is not allowed", comp)
		}
	}
	return nil
}
