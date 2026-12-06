package publish

import (
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	policyFollowUpFilingSettleInterval = "follow_up_filing.settle_interval"
	policyFollowUpFilingMaxPerDay      = "follow_up_filing.max_per_day"
	policyFollowUpFilingMaxDepth       = "follow_up_filing.max_depth"
	policyFollowUpFilingMaxPerRun      = "follow_up_filing.max_per_run"
)

var errFollowUpFilingCapsInvalid = errors.New("follow-up filing cap policy value is malformed")

type followUpFilingCaps struct {
	SettleInterval time.Duration
	MaxPerDay      int
	MaxDepth       int
	MaxPerRun      int
}

var defaultFollowUpFilingCaps = followUpFilingCaps{
	SettleInterval: 10 * time.Minute,
	MaxPerDay:      10,
	MaxDepth:       2,
	MaxPerRun:      5,
}

func parseFollowUpFilingCaps(policy domain.ResolvedPolicy) (followUpFilingCaps, error) {
	caps := defaultFollowUpFilingCaps
	for _, k := range policy.Keys {
		switch k.Key {
		case policyFollowUpFilingSettleInterval:
			interval, err := time.ParseDuration(k.Value)
			if err != nil || interval <= 0 {
				return followUpFilingCaps{}, fmt.Errorf("%s: %w", k.Key, errFollowUpFilingCapsInvalid)
			}
			caps.SettleInterval = interval
		case policyFollowUpFilingMaxPerDay, policyFollowUpFilingMaxDepth, policyFollowUpFilingMaxPerRun:
			limit, err := strconv.Atoi(k.Value)
			if err != nil || limit <= 0 {
				return followUpFilingCaps{}, fmt.Errorf("%s: %w", k.Key, errFollowUpFilingCapsInvalid)
			}
			switch k.Key {
			case policyFollowUpFilingMaxPerDay:
				caps.MaxPerDay = limit
			case policyFollowUpFilingMaxDepth:
				caps.MaxDepth = limit
			case policyFollowUpFilingMaxPerRun:
				caps.MaxPerRun = limit
			}
		}
	}
	return caps, nil
}
