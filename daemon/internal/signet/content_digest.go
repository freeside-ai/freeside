package signet

import (
	"encoding/json"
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
	return contentDigestOf(struct {
		Run      Run         `json:"run"`
		Timeline RunTimeline `json:"timeline"`
	}{
		Run:      run,
		Timeline: timeline,
	})
}

func taskContentDigest(task Task, record TaskTimeline) (domain.Digest, error) {
	timeline := clientTaskTimeline(record)
	timeline.AsOfRevision = 0
	timeline.AsOf = time.Time{}
	for _, section := range timeline.Sections {
		for j := range section.Runs {
			section.Runs[j].Clocks = nil
		}
	}
	return contentDigestOf(struct {
		Task     Task               `json:"task"`
		Timeline ClientTaskTimeline `json:"timeline"`
	}{
		Task:     task,
		Timeline: timeline,
	})
}
