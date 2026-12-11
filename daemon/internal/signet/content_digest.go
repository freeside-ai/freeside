package signet

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func contentDigestOf(value any) (domain.Digest, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return domain.Digest(contentaddr.Sum(body)), nil
}

func runContentDigest(run Run, timeline RunTimeline) (domain.Digest, error) {
	timeline.AsOfRevision = 0
	timeline.AsOf = time.Time{}
	timeline.Clocks = nil
	timeline.CurrentVerificationStep = nil
	timeline.Hold = renderHold(timeline.Hold)
	return contentDigestOf(struct {
		Run      Run         `json:"run"`
		Timeline RunTimeline `json:"timeline"`
	}{
		Run:      run,
		Timeline: timeline,
	})
}

func taskContentDigest(task Task, timeline TaskTimeline) (domain.Digest, error) {
	timeline.AsOfRevision = 0
	timeline.AsOf = time.Time{}
	sections := make([]TaskTimelineSection, len(timeline.Sections))
	for i, section := range timeline.Sections {
		section.Runs = slices.Clone(section.Runs)
		for j := range section.Runs {
			section.Runs[j].Clocks = nil
			section.Runs[j].Hold = renderHold(section.Runs[j].Hold)
		}
		sections[i] = section
	}
	timeline.Sections = sections
	return contentDigestOf(struct {
		Task     Task         `json:"task"`
		Timeline TaskTimeline `json:"timeline"`
	}{
		Task:     task,
		Timeline: timeline,
	})
}
