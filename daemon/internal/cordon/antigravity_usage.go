package cordon

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type antigravityUsageWindow struct {
	window   string
	cliLabel string
	length   time.Duration
}

var antigravityUsageWindows = map[string]antigravityUsageWindow{
	"gemini-weekly": {window: "gemini_weekly", cliLabel: "weekly", length: 7 * 24 * time.Hour},
	"gemini-5h":     {window: "gemini_five_hour", cliLabel: "5h", length: 5 * time.Hour},
}

var (
	errAntigravityUsageUnread = errors.New("the Antigravity usage answer could not be read")
	errAntigravityUsageSpent  = errors.New(
		"the Antigravity usage answer reports a model turn or tokens, so it did not come from the account call alone")
	errAntigravityUsageNoWindow = errors.New("the Antigravity usage answer names no Gemini window Freeside tracks")
	errAntigravityUsageFailed   = errors.New("the Antigravity usage call failed")
)

var antigravityBucketIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type antigravityUsageAnswer struct {
	NumTurns *int                       `json:"num_turns"`
	Usage    map[string]json.RawMessage `json:"usage"`
	Command  struct {
		Data struct {
			Groups []struct {
				Buckets []antigravityUsageBucket `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type antigravityUsageBucket struct {
	ID                string   `json:"id"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
}

func ReadAntigravityUsage(
	answer AntigravityAnswer, request runnerio.UsageCollectionRequest, observedAt time.Time,
) (runnerio.UsageCollection, error) {
	if answer.ExitCode != 0 {
		return runnerio.UsageCollection{}, fmt.Errorf("%w: it exited %d", errAntigravityUsageFailed, answer.ExitCode)
	}
	if answer.Truncated {
		return runnerio.UsageCollection{}, errAntigravityUsageUnread
	}
	return decodeAntigravityUsage(answer.Stdout, request, observedAt)
}

func decodeAntigravityUsage(
	stdout []byte, request runnerio.UsageCollectionRequest, observedAt time.Time,
) (runnerio.UsageCollection, error) {
	var answer antigravityUsageAnswer
	if err := strictjson.DecodeAllowingUnknownFields(
		stdout, &answer, strictjson.RejectInvalidUTF8, strictjson.Limit(MaxAntigravityAnswer),
	); err != nil {
		return runnerio.UsageCollection{}, errAntigravityUsageUnread
	}
	if err := refuseSpentAntigravityUsage(answer); err != nil {
		return runnerio.UsageCollection{}, err
	}
	var (
		windows []domain.WindowReading
		dropped []string
		unnamed int
	)
	seen := map[string]bool{}
	for _, group := range answer.Command.Data.Groups {
		for _, bucket := range group.Buckets {
			_, tracked := antigravityUsageWindows[bucket.ID]
			reading, ok := antigravityBucketReading(bucket, request, observedAt)
			switch {
			case tracked && (!ok || seen[reading.Window]):
				return runnerio.UsageCollection{}, errAntigravityUsageUnread
			case ok:
				seen[reading.Window] = true
				windows = append(windows, reading)
			case antigravityBucketIDPattern.MatchString(bucket.ID):
				dropped = append(dropped, bucket.ID)
			default:
				unnamed++
			}
		}
	}
	if len(windows) == 0 {
		return runnerio.UsageCollection{}, errAntigravityUsageNoWindow
	}
	return runnerio.UsageCollection{
		Availability: domain.AvailabilitySupported,
		Windows:      windows,
		Detail:       antigravityUsageDetail(dropped, unnamed),
	}, nil
}

func refuseSpentAntigravityUsage(answer antigravityUsageAnswer) error {
	if answer.NumTurns == nil || answer.Usage["total_tokens"] == nil {
		return errAntigravityUsageUnread
	}
	if *answer.NumTurns != 0 {
		return errAntigravityUsageSpent
	}
	for name, raw := range answer.Usage {
		if !strings.HasSuffix(name, "_tokens") {
			continue
		}
		var count *float64
		if err := json.Unmarshal(raw, &count); err != nil || count == nil {
			return errAntigravityUsageUnread
		}
		if *count != 0 {
			return errAntigravityUsageSpent
		}
	}
	return nil
}

func antigravityBucketReading(
	bucket antigravityUsageBucket, request runnerio.UsageCollectionRequest, observedAt time.Time,
) (domain.WindowReading, bool) {
	known, ok := antigravityUsageWindows[bucket.ID]
	if !ok || bucket.Window != known.cliLabel || bucket.RemainingFraction == nil {
		return domain.WindowReading{}, false
	}
	fraction := *bucket.RemainingFraction
	if math.IsNaN(fraction) || fraction < 0 || fraction > 1 {
		return domain.WindowReading{}, false
	}
	reset, err := time.Parse(time.RFC3339, bucket.ResetTime)
	if err != nil {
		return domain.WindowReading{}, false
	}
	used := int(math.Round((1 - fraction) * 100))
	status := domain.WindowStatusAllowed
	if fraction == 0 {
		status = domain.WindowStatusExhausted
	}
	length := known.length
	reading := domain.WindowReading{
		Window: known.window, EnrollmentID: request.Enrollment.ID, Generation: request.Generation,
		Status: status, UsedPercent: &used, Length: &length, ObservedAt: observedAt.UTC(),
	}
	if reset.Unix() != 0 {
		resetUTC := reset.UTC()
		reading.ResetsAt = &resetUTC
	}
	return reading, true
}

func antigravityUsageDetail(dropped []string, unnamed int) string {
	detail := "read with `agy usage --json`"
	if len(dropped) != 0 {
		slices.Sort(dropped)
		detail += "; buckets not tracked: " + strings.Join(slices.Compact(dropped), ", ")
	}
	if unnamed != 0 {
		detail += fmt.Sprintf("; %d bucket(s) with an unreadable id not tracked", unnamed)
	}
	return detail
}
