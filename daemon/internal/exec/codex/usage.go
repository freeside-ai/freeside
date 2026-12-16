package codex

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

const maxUsageBytes = 1 << 20

var (
	errUsageReply = errors.New("the Codex CLI returned invalid usage data. Check the pinned CLI version and retry")
	limitSlug     = regexp.MustCompile(`^[a-z][a-z0-9._-]{0,79}$`)
	accountUUID   = regexp.MustCompile(`[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}`)
)

type rateWindow struct {
	Used    *int   `json:"usedPercent"`
	Minutes *int64 `json:"windowDurationMins"`
	Reset   *int64 `json:"resetsAt"`
}

type rateBucket struct {
	Reached      string      `json:"rateLimitReachedType"`
	SpendControl bool        `json:"spendControlReached"`
	ID           string      `json:"limitId"`
	Plan         string      `json:"planType"`
	Primary      *rateWindow `json:"primary"`
	Secondary    *rateWindow `json:"secondary"`
}

type rateResult struct {
	Allowed *bool                 `json:"ordinaryUsageAllowed"`
	Account string                `json:"accountId"`
	Default *rateBucket           `json:"rateLimits"`
	Buckets map[string]rateBucket `json:"rateLimitsByLimitId"`
	Credits *struct {
		Available *int `json:"availableCount"`
	} `json:"rateLimitResetCredits"`
}

func UsageResult(body []byte, req runnerio.UsageCollectionRequest, at time.Time) (runnerio.UsageCollection, error) {
	var result rateResult
	var empty runnerio.UsageCollection
	if strictjson.DecodeAllowingUnknownFields(body, &result, strictjson.RejectInvalidUTF8, maxUsageBytes) != nil ||
		result.Default == nil || result.Allowed == nil || len(result.Buckets) > 64 ||
		(result.Account != "" && result.Account != req.Enrollment.AccountBinding) {
		return empty, errUsageReply
	}
	out := runnerio.UsageCollection{Availability: domain.AvailabilitySupported}
	if result.Credits != nil {
		n := result.Credits.Available
		if n == nil || *n < 0 || *n > 1000000 {
			return empty, errUsageReply
		}
		out.Detail = fmt.Sprintf("Available Codex reset credits: %d", *n)
	}
	if result.Default.ID == "" {
		result.Default.ID = "codex"
	}
	if err := result.Default.appendTo(&out, req, at, result.Allowed); err != nil {
		return empty, err
	}
	for id, bucket := range result.Buckets {
		if id == "" || bucket.ID != "" && bucket.ID != id {
			return empty, errUsageReply
		}
		if id == result.Default.ID {
			continue
		}
		bucket.ID = id
		if err := bucket.appendTo(&out, req, at, result.Allowed); err != nil {
			return empty, err
		}
	}
	if len(out.Windows) == 0 {
		return empty, errUsageReply
	}
	return out, nil
}

func (b rateBucket) appendTo(out *runnerio.UsageCollection, req runnerio.UsageCollectionRequest, at time.Time, allowed *bool) error {
	if b.SpendControl || b.Reached != "" && b.Reached != "rate_limit_reached" {
		return errors.New("the Codex provider reported a non-window limit. Check workspace credits and spending controls")
	}
	account := strings.ToLower(req.Enrollment.AccountBinding)
	if !limitSlug.MatchString(b.ID) || accountUUID.MatchString(b.ID) || account != "" && strings.Contains(b.ID, account) {
		return errUsageReply
	}
	switch b.Plan {
	case "", "unknown":
	case "free", "go", "plus", "pro", "prolite", "promax", "team", "self_serve_business_prolite",
		"self_serve_business_usage_based", "business", "ent26", "hc_consumption", "law", "finserv",
		"enterprise_cbp_automation", "enterprise_cbp_usage_based", "enterprise", "edu", "edu_plus", "edu_pro", "sci", "sci_plus":
		if out.Plan == nil {
			out.Plan = &b.Plan
		}
	default:
		return errUsageReply
	}
	key := strings.NewReplacer("_", "_u", "-", "_h", ".", "_d").Replace(b.ID)
	permitted := b.ID == "codex" && allowed != nil && *allowed
	if permitted && b.Reached == "rate_limit_reached" {
		return errUsageReply
	}
	denied := b.Reached == "rate_limit_reached" || b.ID == "codex" && allowed != nil && !*allowed
	first := len(out.Windows)
	exhausted := false
	for i, window := range []*rateWindow{b.Primary, b.Secondary} {
		if window == nil {
			continue
		}
		if window.Used == nil || *window.Used < 0 || *window.Used > 100 ||
			window.Minutes != nil && (*window.Minutes < 1 || *window.Minutes > 366*24*60) ||
			window.Reset != nil && (*window.Reset < 1 || *window.Reset > 253402300799) {
			return errUsageReply
		}
		reading := domain.WindowReading{
			Window:       key + []string{"_primary", "_secondary"}[i],
			EnrollmentID: req.Enrollment.ID, Generation: req.Generation, ObservedAt: at.UTC(),
			UsedPercent: window.Used, Status: domain.WindowStatusAllowed,
		}
		if window.Minutes != nil {
			reading.Length = new(time.Duration(*window.Minutes) * time.Minute)
		}
		if window.Reset != nil {
			reading.ResetsAt = new(time.Unix(*window.Reset, 0).UTC())
		}
		if *window.Used == 100 && !permitted {
			reading.Status = domain.WindowStatusExhausted
			exhausted = true
		}
		if reading.Validate() != nil {
			return errUsageReply
		}
		out.Windows = append(out.Windows, reading)
		if b.ID != "codex" {
			out.ModelWindows = append(out.ModelWindows, domain.ModelWindow{RouteModelID: b.ID, Window: reading.Window})
		}
	}
	if denied && !exhausted {
		if len(out.Windows)-first != 1 {
			return errors.New("the provider denied Codex usage without identifying the affected window. Check subscription limits")
		}
		out.Windows[first].Status = domain.WindowStatusExhausted
	}
	return nil
}

func UsageUpdate(body []byte, req runnerio.UsageCollectionRequest, at time.Time) ([]domain.WindowReading, error) {
	var event struct {
		Method string     `json:"method"`
		Params rateResult `json:"params"`
	}
	if strictjson.DecodeAllowingUnknownFields(body, &event, strictjson.RejectInvalidUTF8, maxUsageBytes) != nil ||
		event.Method != "account/rateLimits/updated" || event.Params.Default == nil ||
		event.Params.Account != "" && event.Params.Account != req.Enrollment.AccountBinding {
		return nil, errUsageReply
	}
	bucket := event.Params.Default
	if bucket.ID == "" {
		bucket.ID = "codex"
	}
	var partial runnerio.UsageCollection
	if err := bucket.appendTo(&partial, req, at, event.Params.Allowed); err != nil {
		return nil, err
	}
	return partial.Windows, nil
}
