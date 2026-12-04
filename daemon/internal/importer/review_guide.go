package importer

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const MaxReviewGuideBytes = 64 << 10

func ReviewGuideOmitted(e export.EvidenceEntry) bool {
	return e.Label == export.ReviewGuideEvidenceLabel && e.Size > MaxReviewGuideBytes
}

type reviewGuideFile struct {
	Stops     []reviewGuideFileStop `json:"stops"`
	Questions *[]string             `json:"questions"`
	Notes     json.RawMessage       `json:"notes"`
}

type reviewGuideFileStop struct {
	Title     string                    `json:"title"`
	Summary   string                    `json:"summary"`
	Attention domain.ReviewAttention    `json:"attention"`
	Excerpts  *[]reviewGuideFileExcerpt `json:"excerpts"`
}

type reviewGuideFileExcerpt struct {
	Path      string                   `json:"path"`
	Side      domain.ReviewExcerptSide `json:"side"`
	StartLine int                      `json:"start_line"`
	EndLine   int                      `json:"end_line"`
	Caption   string                   `json:"caption"`
}

func DecodeReviewGuide(body []byte) (domain.ReviewGuide, []domain.ReviewGuideTrim, error) {
	_, trimmed, trims, err := decodeReviewGuide(body)
	return trimmed, trims, err
}

func decodeReviewGuide(body []byte) (written, trimmed domain.ReviewGuide, trims []domain.ReviewGuideTrim, err error) {
	written, err = decodeWrittenReviewGuide(body)
	if err != nil {
		return domain.ReviewGuide{}, domain.ReviewGuide{}, nil, err
	}
	trimmed, trims, err = trimReviewGuide(written)
	if err != nil {
		return domain.ReviewGuide{}, domain.ReviewGuide{}, nil, fmt.Errorf("%w: %w", ErrEvidenceInvalid, err)
	}
	if err := validateUnresolvedReviewGuide(trimmed); err != nil {
		return domain.ReviewGuide{}, domain.ReviewGuide{}, nil, fmt.Errorf("%w: %w", ErrEvidenceInvalid, err)
	}
	return written, trimmed, trims, nil
}

func decodeWrittenReviewGuide(body []byte) (domain.ReviewGuide, error) {
	var file reviewGuideFile
	if err := strictjson.Decode(
		body, &file, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxReviewGuideBytes),
	); err != nil {
		return domain.ReviewGuide{}, fmt.Errorf("decode review guide: %w: %w", ErrEvidenceInvalid, err)
	}
	if file.Questions == nil {
		return domain.ReviewGuide{}, fmt.Errorf("review guide questions is missing or null: %w", ErrEvidenceInvalid)
	}
	if file.Notes == nil {
		return domain.ReviewGuide{}, fmt.Errorf("review guide notes is missing: %w", ErrEvidenceInvalid)
	}
	var notes *string
	if err := json.Unmarshal(file.Notes, &notes); err != nil {
		return domain.ReviewGuide{}, fmt.Errorf("decode review guide notes: %w: %w", ErrEvidenceInvalid, err)
	}
	guide := domain.ReviewGuide{Questions: *file.Questions, Notes: notes}
	if file.Stops != nil {
		guide.Stops = make([]domain.ReviewStop, 0, len(file.Stops))
	}
	for i, stop := range file.Stops {
		if stop.Excerpts == nil {
			return domain.ReviewGuide{}, fmt.Errorf("review guide stop %d excerpts is missing or null: %w",
				i, ErrEvidenceInvalid)
		}
		excerpts := make([]domain.ReviewExcerpt, 0, len(*stop.Excerpts))
		for _, e := range *stop.Excerpts {
			excerpts = append(excerpts, domain.ReviewExcerpt{
				Path: e.Path, Side: e.Side, StartLine: e.StartLine, EndLine: e.EndLine, Caption: e.Caption,
			})
		}
		guide.Stops = append(guide.Stops, domain.ReviewStop{
			Title: stop.Title, Summary: stop.Summary, Attention: stop.Attention, Excerpts: excerpts,
		})
	}
	return guide, nil
}

func trimReviewGuide(written domain.ReviewGuide) (domain.ReviewGuide, []domain.ReviewGuideTrim, error) {
	var trims []domain.ReviewGuideTrim
	record := func(trim domain.ReviewGuideTrim, kept bool) {
		if kept {
			trims = append(trims, trim)
		}
	}
	guide := written
	if n := len(written.Stops); n > domain.MaxReviewGuideStops {
		record(domain.ReviewGuideTrim{
			Cap: domain.ReviewGuideCapStops, Limit: domain.MaxReviewGuideStops, Found: n,
		}, true)
	}
	guide.Stops = make([]domain.ReviewStop, 0, min(len(written.Stops), domain.MaxReviewGuideStops))
	for i, stop := range written.Stops {
		keptStop := i < domain.MaxReviewGuideStops
		at := func(trim domain.ReviewGuideTrim) domain.ReviewGuideTrim {
			index := i
			trim.Stop = &index
			return trim
		}
		var trim *domain.ReviewGuideTrim
		if stop.Title, trim = trimReviewGuideText(
			domain.ReviewGuideCapTitle, stop.Title, domain.MaxReviewStopTitleRunes); trim != nil {
			record(at(*trim), keptStop)
		}
		if stop.Summary, trim = trimReviewGuideText(
			domain.ReviewGuideCapSummary, stop.Summary, domain.MaxReviewStopSummaryRunes); trim != nil {
			record(at(*trim), keptStop)
		}
		if n := len(stop.Excerpts); n > domain.MaxReviewStopExcerpts {
			record(at(domain.ReviewGuideTrim{
				Cap: domain.ReviewGuideCapStopExcerpts, Limit: domain.MaxReviewStopExcerpts, Found: n,
			}), keptStop)
		}
		excerpts := make([]domain.ReviewExcerpt, 0, min(len(stop.Excerpts), domain.MaxReviewStopExcerpts))
		for j, excerpt := range stop.Excerpts {
			kept := keptStop && j < domain.MaxReviewStopExcerpts
			atExcerpt := func(trim domain.ReviewGuideTrim) domain.ReviewGuideTrim {
				trim = at(trim)
				index := j
				trim.Excerpt = &index
				return trim
			}
			if span := excerpt.EndLine - excerpt.StartLine + 1; excerpt.StartLine >= 1 &&
				excerpt.StartLine <= excerpt.EndLine && span > domain.MaxReviewExcerptLines {
				excerpt.EndLine = excerpt.StartLine + domain.MaxReviewExcerptLines - 1
				record(atExcerpt(domain.ReviewGuideTrim{
					Cap: domain.ReviewGuideCapExcerptLines, Limit: domain.MaxReviewExcerptLines, Found: span,
				}), kept)
			}
			if excerpt.Caption, trim = trimReviewGuideText(
				domain.ReviewGuideCapCaption, excerpt.Caption, domain.MaxReviewExcerptCaptionRunes); trim != nil {
				record(atExcerpt(*trim), kept)
			}
			if err := validateUnresolvedExcerpt(excerpt); err != nil {
				return domain.ReviewGuide{}, nil, fmt.Errorf("review guide stop %d: excerpt %d: %w", i, j, err)
			}
			if j < domain.MaxReviewStopExcerpts {
				excerpts = append(excerpts, excerpt)
			}
		}
		stop.Excerpts = excerpts
		check := stop
		check.Excerpts = nil
		if err := check.Validate(); err != nil {
			return domain.ReviewGuide{}, nil, fmt.Errorf("review guide stop %d: %w", i, err)
		}
		if keptStop {
			guide.Stops = append(guide.Stops, stop)
		}
	}
	if n := len(written.Questions); n > domain.MaxReviewGuideQuestions {
		record(domain.ReviewGuideTrim{
			Cap: domain.ReviewGuideCapQuestions, Limit: domain.MaxReviewGuideQuestions, Found: n,
		}, true)
	}
	guide.Questions = make([]string, 0, min(len(written.Questions), domain.MaxReviewGuideQuestions))
	for i, question := range written.Questions {
		if question == "" {
			return domain.ReviewGuide{}, nil, fmt.Errorf("review guide question %d is empty: %w",
				i, domain.ErrInvalidReviewGuide)
		}
		kept := i < domain.MaxReviewGuideQuestions
		cut, trim := trimReviewGuideText(domain.ReviewGuideCapQuestion, question, domain.MaxReviewGuideQuestionRunes)
		if trim != nil {
			index := i
			trim.Question = &index
			record(*trim, kept)
		}
		if kept {
			guide.Questions = append(guide.Questions, cut)
		}
	}
	if written.Notes != nil {
		notes, trim := trimReviewGuideText(domain.ReviewGuideCapNotes, *written.Notes, domain.MaxReviewGuideNotesRunes)
		guide.Notes = &notes
		if trim != nil {
			record(*trim, true)
		}
	}
	return guide, trims, nil
}

func trimReviewGuideText(kind domain.ReviewGuideCap, value string, limit int) (string, *domain.ReviewGuideTrim) {
	n := utf8.RuneCountInString(value)
	if n <= limit {
		return value, nil
	}
	runes := []rune(value)
	return string(runes[:limit-1]) + "…", &domain.ReviewGuideTrim{Cap: kind, Limit: limit, Found: n}
}

func validateUnresolvedExcerpt(excerpt domain.ReviewExcerpt) error {
	placeholder := ""
	excerpt.Text, excerpt.UnresolvedReason = &placeholder, nil
	return excerpt.Validate()
}

func validateUnresolvedReviewGuide(guide domain.ReviewGuide) error {
	placeholder := ""
	check := guide
	check.HeadSHA, check.ClaimDigest = "unresolved", "unresolved"
	check.Stops = make([]domain.ReviewStop, len(guide.Stops))
	for i, stop := range guide.Stops {
		stop.Excerpts = append([]domain.ReviewExcerpt(nil), stop.Excerpts...)
		for j := range stop.Excerpts {
			stop.Excerpts[j].Text = &placeholder
		}
		check.Stops[i] = stop
	}
	return check.Validate()
}

func reviewGuideStrings(guide domain.ReviewGuide) []string {
	out := append([]string(nil), guide.Questions...)
	if guide.Notes != nil {
		out = append(out, *guide.Notes)
	}
	for _, stop := range guide.Stops {
		out = append(out, stop.Title, stop.Summary)
		for _, e := range stop.Excerpts {
			out = append(out, e.Path, e.Caption)
		}
	}
	return out
}

type reviewGuideImport struct {
	findings []Finding
	notice   *domain.ReviewGuideNotice
	omitted  bool
}

func reviewGuideClaim(e export.EvidenceEntry, info blobInfo, maxScan int64) (reviewGuideImport, error) {
	if e.MediaType != "application/json" ||
		e.Provenance.HeadBinding != export.EvidenceHeadIndependent ||
		e.Provenance.SourceHeadSHA != "" ||
		e.Provenance.SensitivityClass == export.EvidenceSensitivityHigh {
		return reviewGuideImport{}, fmt.Errorf("evidence entry %q declares media type %q, head binding %q, sensitivity %q; "+
			"want the launcher's application/json, head_independent, not high_sensitivity: %w",
			e.Label, e.MediaType, e.Provenance.HeadBinding, e.Provenance.SensitivityClass, ErrEvidenceInvalid)
	}
	if ReviewGuideOmitted(e) {
		omission := domain.ReviewGuideOmissionFileTooLarge
		entry := reviewGuideImport{
			notice:  &domain.ReviewGuideNotice{Omission: &omission, Trims: []domain.ReviewGuideTrim{}},
			omitted: true,
		}
		if e.Size <= maxScan {
			body, err := readScanBlob(info, e.Digest)
			if err != nil {
				return reviewGuideImport{}, fmt.Errorf("read evidence entry %q: %w", e.Label, err)
			}
			entry.findings = scanText(e.Label, body)
		}
		return entry, nil
	}
	body, err := readScanBlob(info, e.Digest)
	if err != nil {
		return reviewGuideImport{}, fmt.Errorf("read evidence entry %q: %w", e.Label, err)
	}
	written, _, trims, err := decodeReviewGuide(body)
	if err != nil {
		return reviewGuideImport{}, fmt.Errorf("evidence entry %q: %w", e.Label, err)
	}
	var entry reviewGuideImport
	if len(trims) > 0 {
		entry.notice = &domain.ReviewGuideNotice{Trims: trims}
	}
	if findings := scanText(e.Label, body); len(findings) > 0 {
		entry.findings = findings
		return entry, nil
	}
	for i, s := range reviewGuideStrings(written) {
		if matches := scanText(e.Label, []byte(s)); len(matches) > 0 {
			match := matches[0]
			match.Detail = fmt.Sprintf("decoded review-guide string %d", i+1)
			entry.findings = []Finding{match}
			return entry, nil
		}
	}
	return entry, nil
}

func checkReviewGuideDigestUnique(claims []domain.AgentClaim) error {
	for _, guide := range claims {
		if guide.Label != export.ReviewGuideEvidenceLabel {
			continue
		}
		for _, other := range claims {
			if other.Label != guide.Label && other.Digest == guide.Digest {
				return fmt.Errorf("evidence entry %q has the same content as %q: %w",
					guide.Label, other.Label, ErrEvidenceInvalid)
			}
		}
	}
	return nil
}

func bindReviewGuideClaim(result *Result) error {
	for i := range result.Claims {
		claim := &result.Claims[i]
		if claim.Label != export.ReviewGuideEvidenceLabel {
			continue
		}
		claim.Provenance.HeadBinding = domain.HeadBound
		claim.Provenance.SourceHeadSHA = result.CommitSHA
		claim.Artifact = agentArtifactID(claim.Provenance, export.Digest(claim.Digest))
		if err := claim.Validate(); err != nil {
			return fmt.Errorf("bind review guide claim: %w", err)
		}
	}
	return nil
}
