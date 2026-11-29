package verify

import (
	"fmt"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

// Defaults. As at the importer's hostile boundary, a zero cap selects
// the default and a negative value is invalid: an accidentally
// unbounded verification must fail the wrong way loudly.
const (
	// DefaultRecipePath is where the trusted recipe lives in a repository
	// that carries one in-tree (the base-commit source); onboarding
	// adopts this path.
	DefaultRecipePath = ".freeside/verify.json"
	// DefaultMaxRecipeBytes caps the recipe blob read; a recipe is a
	// small command list, so a megabyte is already generous.
	DefaultMaxRecipeBytes = 1 << 20
	// DefaultMaxTranscriptBytes caps the assembled command transcript.
	DefaultMaxTranscriptBytes = 1 << 20
	// DefaultCommandTimeout bounds one recipe command, aligned with the
	// §5.12 stage-active-time budget example.
	DefaultCommandTimeout = 45 * time.Minute
)

// Options configures one verification. The zero value of every field
// except HeadSHA, BaseSHA, InvocationID, RecipeSource, Rooms, and
// ScratchParent selects a documented default.
type Options struct {
	// HeadSHA is the candidate commit to verify: the importer's
	// Result.CommitSHA, supplied from the daemon's own records.
	// Required, 40 lowercase hex.
	HeadSHA string
	// EvaluatedSHA, when set, is the commit whose tree is materialized
	// and inspected instead of HeadSHA's: the prospective merge of
	// HeadSHA into BaseSHA that a base-advance re-entry verifies. It
	// must be a merge commit with exactly the parents BaseSHA then
	// HeadSHA. The evidence still binds HeadSHA, the head the forge
	// shows; the report records all three. Empty verifies HeadSHA's own
	// tree. 40 lowercase hex when set.
	EvaluatedSHA string
	// BaseSHA is the enforced base the candidate was imported onto; the
	// base-commit recipe source reads the recipe at exactly this commit.
	// Required, 40 lowercase hex.
	BaseSHA string
	// InvocationID is the verifier invocation recorded in every evidence
	// artifact's provenance (§5.15). Required.
	InvocationID domain.InvocationID
	// RecipeSource declares where the trusted recipe loads from (§5.8).
	// Required: there is no default source and never a candidate one.
	RecipeSource RecipeSource
	// RecipePath is the recipe's in-tree path, used by the base-commit
	// source and by divergence detection. Empty means DefaultRecipePath.
	RecipePath string
	// Rooms maps each execution class to the room that runs the recipe's
	// commands of that class in the materialized workspace. Required and
	// non-empty; every key a valid class and every room non-nil. A recipe
	// that names a class absent here fails with ErrRoomUnavailable before
	// any workspace is materialized.
	Rooms map[ExecutionClass]Room
	// ScratchParent is the directory each verification's private scratch
	// (the git runner's home, the history .git, and every command's
	// workspace) is created in. A room copies or mounts a workspace after
	// its exact-tree check, so the caller names a directory a cordoned
	// writer can't write: one inside the daemon's root, never the
	// temporary directory, which a cordoned writer must be able to write.
	// Required, absolute, and clean; there is no default.
	ScratchParent string
	// ApprovedRecipes is the trusted policy's approved-recipe set;
	// publish eligibility of the emitted evidence derives from it. Nil
	// approves nothing, so evidence is emitted publish-ineligible: the
	// fail-closed direction.
	ApprovedRecipes map[domain.Digest]bool
	// Changes is the audited account of what the verified tree changes
	// against BaseSHA: the importer's change account, or the diff from
	// BaseSHA to the verified tree. Verification-control flagging reads
	// it, and it decides which recipe commands run (Recipe.Skips), so it
	// must be the full change set; a partial one skips commands a missing
	// path should run. Empty runs every command. The verifier never
	// re-derives the diff.
	Changes []importer.Change
	// BuildCache unpacks the build cache each command of a BuildCacheRoom
	// starts with. Nil starts every command cold. It never decides whether
	// a command runs or what its result is.
	BuildCache BuildCacheSource
	// GitPath is the git binary to run; empty means "git" from PATH.
	GitPath string
	// Now is the instant stamped as the emitted evidence's
	// EvidenceMetadata.CreatedAt (§5.15). The daemon injects its own clock;
	// a zero value defaults (and is normalized) to the current UTC time in
	// withDefaults, so the producer (buildEvidence) never reads a wall clock
	// directly and stays a deterministic function of its options.
	Now time.Time
	// Policy is the verification's policy surface.
	Policy Policy
}

// Policy is the verification's policy surface: the widen-only
// verification-control pattern extension and the execution caps.
type Policy struct {
	// ExtraVerificationControlPatterns is ADDED to the mandatory §5.6
	// verification-control class; it can widen the class but never
	// narrows or disables it (the defaults always apply).
	ExtraVerificationControlPatterns []string
	// MaxRecipeBytes caps the recipe blob reads (trusted base and
	// candidate head copies alike).
	MaxRecipeBytes int64
	// MaxTranscriptBytes caps the assembled command transcript.
	MaxTranscriptBytes int64
	// CommandTimeout bounds each recipe command; a command that
	// overruns is killed and recorded as a failed step.
	CommandTimeout time.Duration
}

// withDefaults returns a copy with every zero field set to its default.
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

// validate rejects an invocation the verification must not even start:
// options are daemon-supplied, so a violation is a caller bug, not
// hostile input, and it fails loud.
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
	// A widening glob that does not compile would silently match nothing
	// (fail open), so a safety widening meant to add coverage would add
	// none. Reject at the boundary instead.
	for _, pat := range o.Policy.ExtraVerificationControlPatterns {
		if err := pathfold.ValidGlob(pat); err != nil {
			return fmt.Errorf("policy pattern %q: %w: %w", pat, err, ErrInvalidOptions)
		}
	}
	return nil
}

// treeSHA is the commit whose tree the verification materializes and
// inspects: the evaluated prospective merge when one is named, the
// candidate head otherwise.
func (o Options) treeSHA() string {
	if o.EvaluatedSHA != "" {
		return o.EvaluatedSHA
	}
	return o.HeadSHA
}

// validRecipePath keeps the daemon-supplied recipe path inside the
// tree and representable everywhere it is used: relative,
// slash-separated, no empty or dot components, no colon (the alias
// normalizer's ADS separator) or backslash, and no glob metacharacters
// (the path joins the verification-control pattern set as a literal;
// an unmatchable pattern would fail open).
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
