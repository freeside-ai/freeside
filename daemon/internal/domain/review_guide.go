package domain

import (
	"fmt"
	"slices"
	"unicode/utf8"
)

const ReviewGuideClaimLabel = "freeside.review-guide"

const (
	MaxReviewGuideStops          = 12
	MaxReviewStopExcerpts        = 4
	MaxReviewGuideQuestions      = 8
	MaxReviewExcerptLines        = 80
	MaxReviewExcerptTextBytes    = 8 << 10
	MaxReviewStopTitleRunes      = 120
	MaxReviewStopSummaryRunes    = 2000
	MaxReviewExcerptCaptionRunes = 300
	MaxReviewExcerptPathRunes    = 1024
	MaxReviewGuideQuestionRunes  = 500
	MaxReviewGuideNotesRunes     = 2000
)

type ReviewAttention string

const (
	ReviewAttentionTradeoff      ReviewAttention = "tradeoff"
	ReviewAttentionContract      ReviewAttention = "contract"
	ReviewAttentionProduct       ReviewAttention = "product"
	ReviewAttentionRisk          ReviewAttention = "risk"
	ReviewAttentionAccessibility ReviewAttention = "accessibility"
)

var AllReviewAttentions = []ReviewAttention{
	ReviewAttentionTradeoff,
	ReviewAttentionContract,
	ReviewAttentionProduct,
	ReviewAttentionRisk,
	ReviewAttentionAccessibility,
}

func (a ReviewAttention) valid() bool {
	switch a {
	case ReviewAttentionTradeoff, ReviewAttentionContract, ReviewAttentionProduct,
		ReviewAttentionRisk, ReviewAttentionAccessibility:
		return true
	default:
		return false
	}
}

type ReviewExcerptSide string

const (
	ReviewExcerptSideHead ReviewExcerptSide = "head"
	ReviewExcerptSideBase ReviewExcerptSide = "base"
)

var AllReviewExcerptSides = []ReviewExcerptSide{
	ReviewExcerptSideHead,
	ReviewExcerptSideBase,
}

func (s ReviewExcerptSide) valid() bool {
	switch s {
	case ReviewExcerptSideHead, ReviewExcerptSideBase:
		return true
	default:
		return false
	}
}

type ReviewExcerptUnresolved string

const (
	ReviewExcerptPathMissing    ReviewExcerptUnresolved = "path_missing"
	ReviewExcerptRangeOutOfFile ReviewExcerptUnresolved = "range_out_of_file"
	ReviewExcerptBinary         ReviewExcerptUnresolved = "binary"
	ReviewExcerptTooLarge       ReviewExcerptUnresolved = "too_large"
)

var AllReviewExcerptUnresolved = []ReviewExcerptUnresolved{
	ReviewExcerptPathMissing,
	ReviewExcerptRangeOutOfFile,
	ReviewExcerptBinary,
	ReviewExcerptTooLarge,
}

func (r ReviewExcerptUnresolved) valid() bool {
	switch r {
	case ReviewExcerptPathMissing, ReviewExcerptRangeOutOfFile,
		ReviewExcerptBinary, ReviewExcerptTooLarge:
		return true
	default:
		return false
	}
}

type ReviewGuide struct {
	HeadSHA     string       `json:"head_sha"`
	ClaimDigest Digest       `json:"claim_digest"`
	Stops       []ReviewStop `json:"stops"`
	Questions   []string     `json:"questions"`
	Notes       *string      `json:"notes"`
}

type ReviewStop struct {
	Title     string          `json:"title"`
	Summary   string          `json:"summary"`
	Attention ReviewAttention `json:"attention"`
	Excerpts  []ReviewExcerpt `json:"excerpts"`
}

type ReviewExcerpt struct {
	Path             string                   `json:"path"`
	Side             ReviewExcerptSide        `json:"side"`
	StartLine        int                      `json:"start_line"`
	EndLine          int                      `json:"end_line"`
	Caption          string                   `json:"caption"`
	Text             *string                  `json:"text"`
	UnresolvedReason *ReviewExcerptUnresolved `json:"unresolved_reason"`
}

func (g ReviewGuide) Validate() error {
	if g.HeadSHA == "" {
		return fmt.Errorf("review guide head_sha: %w", ErrInvalidReviewGuide)
	}
	if g.ClaimDigest == "" {
		return fmt.Errorf("review guide claim_digest: %w", ErrInvalidReviewGuide)
	}
	if n := len(g.Stops); n == 0 || n > MaxReviewGuideStops {
		return fmt.Errorf("review guide has %d stops, want 1 to %d: %w",
			n, MaxReviewGuideStops, ErrInvalidReviewGuide)
	}
	for i, stop := range g.Stops {
		if err := stop.Validate(); err != nil {
			return fmt.Errorf("review guide stop %d: %w", i, err)
		}
	}
	if n := len(g.Questions); n > MaxReviewGuideQuestions {
		return fmt.Errorf("review guide has %d questions, limit %d: %w",
			n, MaxReviewGuideQuestions, ErrInvalidReviewGuide)
	}
	for i, q := range g.Questions {
		if err := checkReviewGuideText("question", q, MaxReviewGuideQuestionRunes); err != nil {
			return fmt.Errorf("review guide question %d: %w", i, err)
		}
	}
	if g.Notes != nil {
		if err := checkReviewGuideText("notes", *g.Notes, MaxReviewGuideNotesRunes); err != nil {
			return fmt.Errorf("review guide: %w", err)
		}
	}
	return nil
}

func (s ReviewStop) Validate() error {
	if err := checkReviewGuideText("title", s.Title, MaxReviewStopTitleRunes); err != nil {
		return err
	}
	if err := checkReviewGuideText("summary", s.Summary, MaxReviewStopSummaryRunes); err != nil {
		return err
	}
	if !s.Attention.valid() {
		return fmt.Errorf("attention %q: %w", s.Attention, ErrInvalidReviewGuide)
	}
	if n := len(s.Excerpts); n > MaxReviewStopExcerpts {
		return fmt.Errorf("%d excerpts, limit %d: %w", n, MaxReviewStopExcerpts, ErrInvalidReviewGuide)
	}
	for i, excerpt := range s.Excerpts {
		if err := excerpt.Validate(); err != nil {
			return fmt.Errorf("excerpt %d: %w", i, err)
		}
	}
	return nil
}

func (e ReviewExcerpt) Validate() error {
	if n := utf8.RuneCountInString(e.Path); n > MaxReviewExcerptPathRunes {
		return fmt.Errorf("path is %d characters, limit %d: %w", n, MaxReviewExcerptPathRunes, ErrInvalidReviewGuide)
	}
	if !canonicalRepoPath(e.Path) {
		return fmt.Errorf("path %q is not a canonical repository path: %w", e.Path, ErrInvalidReviewGuide)
	}
	if !e.Side.valid() {
		return fmt.Errorf("side %q: %w", e.Side, ErrInvalidReviewGuide)
	}
	if e.StartLine < 1 || e.StartLine > e.EndLine {
		return fmt.Errorf("line range %d-%d: %w", e.StartLine, e.EndLine, ErrInvalidReviewGuide)
	}
	if span := e.EndLine - e.StartLine + 1; span > MaxReviewExcerptLines {
		return fmt.Errorf("line range %d-%d spans %d lines, limit %d: %w",
			e.StartLine, e.EndLine, span, MaxReviewExcerptLines, ErrInvalidReviewGuide)
	}
	if err := checkReviewGuideText("caption", e.Caption, MaxReviewExcerptCaptionRunes); err != nil {
		return err
	}
	switch {
	case e.Text == nil && e.UnresolvedReason == nil:
		return fmt.Errorf("excerpt has neither text nor unresolved_reason: %w", ErrInvalidReviewGuide)
	case e.Text != nil && e.UnresolvedReason != nil:
		return fmt.Errorf("excerpt has both text and unresolved_reason: %w", ErrInvalidReviewGuide)
	case e.Text != nil:
		if !utf8.ValidString(*e.Text) {
			return fmt.Errorf("excerpt text is not UTF-8: %w", ErrInvalidReviewGuide)
		}
		if n := len(*e.Text); n > MaxReviewExcerptTextBytes {
			return fmt.Errorf("excerpt text is %d bytes, limit %d: %w",
				n, MaxReviewExcerptTextBytes, ErrInvalidReviewGuide)
		}
	default:
		if !e.UnresolvedReason.valid() {
			return fmt.Errorf("unresolved_reason %q: %w", *e.UnresolvedReason, ErrInvalidReviewGuide)
		}
	}
	return nil
}

func (i AttentionItem) validateReviewGuide() error {
	g := i.ReviewGuide
	if i.Type != AttentionReadyForFinalReview {
		return fmt.Errorf("item %s type %q carries a review guide: %w",
			i.ID, i.Type, ErrCardFactOutsideItem)
	}
	if err := g.Validate(); err != nil {
		return fmt.Errorf("item %s review_guide: %w", i.ID, err)
	}
	if g.HeadSHA != i.PRHeadSHA {
		return fmt.Errorf("item %s review guide head %q, want pr_head_sha %q: %w",
			i.ID, g.HeadSHA, i.PRHeadSHA, ErrCardFactInconsistent)
	}
	var claim AgentClaim
	named, labeled := 0, 0
	for _, c := range i.AgentClaims {
		if c.Digest == g.ClaimDigest {
			named++
			claim = c
		}
		if c.Label == ReviewGuideClaimLabel {
			labeled++
		}
	}
	if named != 1 || labeled != 1 || claim.Label != ReviewGuideClaimLabel {
		return fmt.Errorf("item %s review guide claim %s names %d claims and %d carry label %q, want one: %w",
			i.ID, g.ClaimDigest, named, labeled, ReviewGuideClaimLabel, ErrCardFactInconsistent)
	}
	if claim.Metadata.MediaType != EvidenceMediaApplicationJSON || claim.Text != nil {
		return fmt.Errorf("item %s review guide claim has media type %q and inline text %t, want %q without text: %w",
			i.ID, claim.Metadata.MediaType, claim.Text != nil, EvidenceMediaApplicationJSON, ErrCardFactInconsistent)
	}
	if claim.Provenance.HeadBinding != HeadBound || claim.Provenance.SourceHeadSHA != g.HeadSHA {
		return fmt.Errorf("item %s review guide claim provenance %q at %q, want head_bound at %q: %w",
			i.ID, claim.Provenance.HeadBinding, claim.Provenance.SourceHeadSHA, g.HeadSHA, ErrCardFactInconsistent)
	}
	if claim.Provenance.SensitivityClass == SensitivityHigh {
		return fmt.Errorf("item %s review guide claim is %q, but the guide is inline: %w",
			i.ID, claim.Provenance.SensitivityClass, ErrCardFactInconsistent)
	}
	return nil
}

func checkReviewGuideText(field, value string, limit int) error {
	if value == "" {
		return fmt.Errorf("%s: %w", field, ErrInvalidReviewGuide)
	}
	if n := utf8.RuneCountInString(value); n > limit {
		return fmt.Errorf("%s is %d characters, limit %d: %w", field, n, limit, ErrInvalidReviewGuide)
	}
	return nil
}

func cloneReviewGuide(in *ReviewGuide) *ReviewGuide {
	if in == nil {
		return nil
	}
	out := *in
	out.Questions = slices.Clone(in.Questions)
	out.Notes = clonePtr(in.Notes)
	if in.Stops != nil {
		out.Stops = make([]ReviewStop, len(in.Stops))
		for i, stop := range in.Stops {
			stop.Excerpts = slices.Clone(stop.Excerpts)
			for j := range stop.Excerpts {
				stop.Excerpts[j].Text = clonePtr(stop.Excerpts[j].Text)
				stop.Excerpts[j].UnresolvedReason = clonePtr(stop.Excerpts[j].UnresolvedReason)
			}
			out.Stops[i] = stop
		}
	}
	return &out
}

type ReviewGuideCap string

const (
	ReviewGuideCapStops        ReviewGuideCap = "stops"
	ReviewGuideCapStopExcerpts ReviewGuideCap = "stop_excerpts"
	ReviewGuideCapQuestions    ReviewGuideCap = "questions"
	ReviewGuideCapExcerptLines ReviewGuideCap = "excerpt_lines"
	ReviewGuideCapTitle        ReviewGuideCap = "title"
	ReviewGuideCapSummary      ReviewGuideCap = "summary"
	ReviewGuideCapCaption      ReviewGuideCap = "caption"
	ReviewGuideCapQuestion     ReviewGuideCap = "question"
	ReviewGuideCapNotes        ReviewGuideCap = "notes"
)

var AllReviewGuideCaps = []ReviewGuideCap{
	ReviewGuideCapStops,
	ReviewGuideCapStopExcerpts,
	ReviewGuideCapQuestions,
	ReviewGuideCapExcerptLines,
	ReviewGuideCapTitle,
	ReviewGuideCapSummary,
	ReviewGuideCapCaption,
	ReviewGuideCapQuestion,
	ReviewGuideCapNotes,
}

func (c ReviewGuideCap) valid() bool {
	switch c {
	case ReviewGuideCapStops, ReviewGuideCapStopExcerpts, ReviewGuideCapQuestions,
		ReviewGuideCapExcerptLines, ReviewGuideCapTitle, ReviewGuideCapSummary,
		ReviewGuideCapCaption, ReviewGuideCapQuestion, ReviewGuideCapNotes:
		return true
	default:
		return false
	}
}

type reviewGuideTrimPlace struct{ stop, excerpt, question bool }

func (c ReviewGuideCap) place() reviewGuideTrimPlace {
	switch c {
	case ReviewGuideCapStops, ReviewGuideCapQuestions, ReviewGuideCapNotes:
		return reviewGuideTrimPlace{}
	case ReviewGuideCapStopExcerpts, ReviewGuideCapTitle, ReviewGuideCapSummary:
		return reviewGuideTrimPlace{stop: true}
	case ReviewGuideCapExcerptLines, ReviewGuideCapCaption:
		return reviewGuideTrimPlace{stop: true, excerpt: true}
	case ReviewGuideCapQuestion:
		return reviewGuideTrimPlace{question: true}
	}
	return reviewGuideTrimPlace{}
}

type ReviewGuideOmission string

const (
	ReviewGuideOmissionFileTooLarge ReviewGuideOmission = "file_too_large"
)

var AllReviewGuideOmissions = []ReviewGuideOmission{
	ReviewGuideOmissionFileTooLarge,
}

func (o ReviewGuideOmission) valid() bool {
	switch o {
	case ReviewGuideOmissionFileTooLarge:
		return true
	default:
		return false
	}
}

type ReviewGuideNotice struct {
	Omission *ReviewGuideOmission `json:"omission"`
	Trims    []ReviewGuideTrim    `json:"trims"`
}

type ReviewGuideTrim struct {
	Cap      ReviewGuideCap `json:"cap"`
	Stop     *int           `json:"stop"`
	Excerpt  *int           `json:"excerpt"`
	Question *int           `json:"question"`
	Limit    int            `json:"limit"`
	Found    int            `json:"found"`
}

func (n ReviewGuideNotice) Validate() error {
	switch {
	case n.Omission != nil && len(n.Trims) > 0:
		return fmt.Errorf("review guide notice has both an omission and trims: %w", ErrInvalidReviewGuide)
	case n.Omission != nil:
		if !n.Omission.valid() {
			return fmt.Errorf("review guide omission %q: %w", *n.Omission, ErrInvalidReviewGuide)
		}
		return nil
	case len(n.Trims) == 0:
		return fmt.Errorf("review guide notice has neither an omission nor trims: %w", ErrInvalidReviewGuide)
	}
	for i, trim := range n.Trims {
		if err := trim.Validate(); err != nil {
			return fmt.Errorf("review guide trim %d: %w", i, err)
		}
	}
	return nil
}

func (t ReviewGuideTrim) Validate() error {
	if !t.Cap.valid() {
		return fmt.Errorf("cap %q: %w", t.Cap, ErrInvalidReviewGuide)
	}
	place := t.Cap.place()
	for _, index := range []struct {
		name  string
		value *int
		want  bool
	}{
		{"stop", t.Stop, place.stop},
		{"excerpt", t.Excerpt, place.excerpt},
		{"question", t.Question, place.question},
	} {
		if (index.value != nil) != index.want {
			return fmt.Errorf("cap %q %s index set %t, want %t: %w",
				t.Cap, index.name, index.value != nil, index.want, ErrInvalidReviewGuide)
		}
		if index.value != nil && *index.value < 0 {
			return fmt.Errorf("cap %q %s index %d: %w", t.Cap, index.name, *index.value, ErrInvalidReviewGuide)
		}
	}
	if t.Limit < 1 || t.Found <= t.Limit {
		return fmt.Errorf("cap %q found %d over limit %d, want found above a positive limit: %w",
			t.Cap, t.Found, t.Limit, ErrInvalidReviewGuide)
	}
	return nil
}

func (i AttentionItem) validateReviewGuideNotice() error {
	n := i.ReviewGuideNotice
	if i.Type != AttentionReadyForFinalReview {
		return fmt.Errorf("item %s type %q carries a review guide notice: %w",
			i.ID, i.Type, ErrCardFactOutsideItem)
	}
	if err := n.Validate(); err != nil {
		return fmt.Errorf("item %s review_guide_notice: %w", i.ID, err)
	}
	if (n.Omission != nil) == (i.ReviewGuide != nil) {
		return fmt.Errorf("item %s review guide notice omission set %t beside guide set %t: %w",
			i.ID, n.Omission != nil, i.ReviewGuide != nil, ErrCardFactInconsistent)
	}
	for j, trim := range n.Trims {
		if !i.ReviewGuide.hasPlace(trim) {
			return fmt.Errorf("item %s review guide trim %d names a place the guide lacks: %w",
				i.ID, j, ErrCardFactInconsistent)
		}
	}
	return nil
}

func (g *ReviewGuide) hasPlace(t ReviewGuideTrim) bool {
	if t.Question != nil && *t.Question >= len(g.Questions) {
		return false
	}
	if t.Stop == nil {
		return true
	}
	if *t.Stop >= len(g.Stops) {
		return false
	}
	return t.Excerpt == nil || *t.Excerpt < len(g.Stops[*t.Stop].Excerpts)
}

func cloneReviewGuideNotice(in *ReviewGuideNotice) *ReviewGuideNotice {
	if in == nil {
		return nil
	}
	out := ReviewGuideNotice{Omission: clonePtr(in.Omission), Trims: slices.Clone(in.Trims)}
	for i := range out.Trims {
		out.Trims[i].Stop = clonePtr(out.Trims[i].Stop)
		out.Trims[i].Excerpt = clonePtr(out.Trims[i].Excerpt)
		out.Trims[i].Question = clonePtr(out.Trims[i].Question)
	}
	return &out
}
