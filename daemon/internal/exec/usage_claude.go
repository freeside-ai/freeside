package exec

import (
	"bytes"
	"encoding/json"
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func ExtractClaudeUsage(
	transcript []byte,
	observedAt time.Time,
	source domain.UsageSource,
	rejectDuplicateKeys func([]byte) error,
) []UsageMeasurement {
	var results [][]UsageMeasurement
	partial := claudePartialUsage{messages: map[string]claudeMessageUsage{}}
	for line := range bytes.SplitSeq(transcript, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || rejectDuplicateKeys(line) != nil {
			continue
		}
		var envelopeType struct {
			Type string `json:"type"`
		}
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &envelopeType, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			continue
		}
		switch envelopeType.Type {
		case "result":
			results = append(results, decodeClaudeUsageResult(line, observedAt.UTC(), source))
		case "assistant":
			partial.add(line)
		}
	}
	if len(results) > 0 {
		return sumClaudeResults(results)
	}
	return partial.measurements(observedAt.UTC())
}

func sumClaudeResults(results [][]UsageMeasurement) []UsageMeasurement {
	var summed []UsageMeasurement
	for _, result := range results {
		if result == nil {
			return nil
		}
		for _, m := range result {
			at := slices.IndexFunc(summed, func(s UsageMeasurement) bool {
				return s.Kind == m.Kind && s.Metric == m.Metric
			})
			switch {
			case at < 0:
				summed = append(summed, m)
			case m.Kind == domain.UsageMeasurementBillableCost:
				summed[at].Quantity = m.Quantity
			case m.Quantity > math.MaxInt64-summed[at].Quantity:
				return nil
			default:
				summed[at].Quantity += m.Quantity
			}
		}
	}
	return summed
}

type claudePartialUsage struct {
	messages map[string]claudeMessageUsage
}

type claudeMessageUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
}

func (p *claudePartialUsage) add(line []byte) {
	var record struct {
		Message *struct {
			ID    string              `json:"id"`
			Usage *claudeMessageUsage `json:"usage"`
		} `json:"message"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		line, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil || record.Message == nil || record.Message.ID == "" || record.Message.Usage == nil {
		return
	}
	p.messages[record.Message.ID] = *record.Message.Usage
}

func (p *claudePartialUsage) measurements(observedAt time.Time) []UsageMeasurement {
	measurements := make([]UsageMeasurement, 0, 3)
	for _, metric := range []struct {
		name     string
		quantity func(claudeMessageUsage) *int64
	}{
		{"input_tokens", func(u claudeMessageUsage) *int64 { return u.InputTokens }},
		{"cache_creation_input_tokens", func(u claudeMessageUsage) *int64 { return u.CacheCreationInputTokens }},
		{"cache_read_input_tokens", func(u claudeMessageUsage) *int64 { return u.CacheReadInputTokens }},
	} {
		var sum int64
		reported := false
		for _, usage := range p.messages {
			quantity := metric.quantity(usage)
			if quantity == nil {
				continue
			}
			if *quantity < 0 || *quantity > math.MaxInt64-sum {
				return nil
			}
			sum += *quantity
			reported = true
		}
		if reported {
			measurements = append(measurements, UsageMeasurement{
				Source: domain.UsageSourcePartialTranscript, Kind: domain.UsageMeasurementReportedUsage,
				Metric: metric.name, Unit: "tokens", Quantity: sum,
				Sequence: 1, ObservedAt: observedAt,
			})
		}
	}
	if len(measurements) == 0 {
		return nil
	}
	return measurements
}

func decodeClaudeUsageResult(
	line []byte, observedAt time.Time, source domain.UsageSource,
) []UsageMeasurement {
	var result struct {
		TotalCostUSD *json.Number `json:"total_cost_usd"`
		Usage        *struct {
			InputTokens              *int64 `json:"input_tokens"`
			OutputTokens             *int64 `json:"output_tokens"`
			CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		line, &result, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return nil
	}

	measurements := make([]UsageMeasurement, 0, 5)
	if result.TotalCostUSD != nil {
		quantity, ok := roundUSDMicros(*result.TotalCostUSD)
		if !ok {
			return nil
		}
		measurements = append(measurements, UsageMeasurement{
			Source: source, Kind: domain.UsageMeasurementBillableCost,
			Metric: "total_cost", Unit: "usd_micros",
			Quantity: quantity,
			Sequence: 1, ObservedAt: observedAt,
		})
	}
	if result.Usage != nil {
		for _, metric := range []struct {
			name     string
			quantity *int64
		}{
			{"input_tokens", result.Usage.InputTokens},
			{"output_tokens", result.Usage.OutputTokens},
			{"cache_creation_input_tokens", result.Usage.CacheCreationInputTokens},
			{"cache_read_input_tokens", result.Usage.CacheReadInputTokens},
		} {
			if metric.quantity == nil {
				continue
			}
			if *metric.quantity < 0 {
				return nil
			}
			measurements = append(measurements, UsageMeasurement{
				Source: source, Kind: domain.UsageMeasurementReportedUsage,
				Metric: metric.name, Unit: "tokens", Quantity: *metric.quantity,
				Sequence: 1, ObservedAt: observedAt,
			})
		}
	}
	if len(measurements) == 0 {
		return nil
	}
	return measurements
}

func roundUSDMicros(number json.Number) (int64, bool) {
	value, ok := new(big.Rat).SetString(number.String())
	if !ok || value.Sign() < 0 {
		return 0, false
	}
	value.Mul(value, big.NewRat(1_000_000, 1))
	quantity, remainder := new(big.Int), new(big.Int)
	quantity.QuoRem(value.Num(), value.Denom(), remainder)
	remainder.Lsh(remainder, 1)
	if remainder.Cmp(value.Denom()) >= 0 {
		quantity.Add(quantity, big.NewInt(1))
	}
	if !quantity.IsInt64() {
		return 0, false
	}
	return quantity.Int64(), true
}

const ClaudeUsageRequestID = "usage-read"

const maxUnixResetSeconds = 253402300799

func ExtractClaudeUsageCapture(
	transcript []byte,
	observedAt time.Time,
	rejectDuplicateKeys func([]byte) error,
) *ClaudeUsageCapture {
	capture := ClaudeUsageCapture{
		ObservedAt: observedAt.UTC(),
		Windows:    []ClaudeUsageWindow{},
		Events:     []ClaudeRateLimitEvent{},
	}
	var answer []byte
	events := map[string]ClaudeRateLimitEvent{}
	resulted := false
	for line := range bytes.SplitSeq(transcript, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if rejectDuplicateKeys(line) != nil {
			return nil
		}
		var record struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string `json:"request_id"`
			} `json:"response"`
		}
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return nil
		}
		switch record.Type {
		case "result":
			resulted = true
		case "rate_limit_event":
			event, ok := decodeClaudeRateLimitEvent(line)
			if !ok {
				return nil
			}
			events[event.Window] = event
		case "control_response":
			if record.Response.RequestID == ClaudeUsageRequestID {
				answer = line
			}
		}
	}
	if !resulted {
		return nil
	}
	for _, window := range slices.Sorted(maps.Keys(events)) {
		capture.Events = append(capture.Events, events[window])
	}
	if answer != nil {
		windows, ok := decodeClaudeUsageAnswer(answer)
		if !ok {
			return nil
		}
		capture.Windows = windows
	}
	if capture.Validate() != nil {
		return nil
	}
	return &capture
}

const claudeRejectedStatus = "rejected"

func ClassifyClaudeQuotaRefusal(
	transcript []byte, rejectDuplicateKeys func([]byte) error,
) *domain.QuotaRefusal {
	events := map[string]ClaudeRateLimitEvent{}
	for line := range bytes.SplitSeq(transcript, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if rejectDuplicateKeys(line) != nil {
			return nil
		}
		var record struct {
			Type string `json:"type"`
		}
		if err := strictjson.DecodeAllowingUnknownFields(
			line, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil {
			return nil
		}
		if record.Type != "rate_limit_event" {
			continue
		}
		event, ok := decodeClaudeRateLimitEvent(line)
		if !ok {
			return nil
		}
		events[event.Window] = event
	}
	var refusal *domain.QuotaRefusal
	for _, event := range events {
		if event.Status != claudeRejectedStatus {
			continue
		}
		if refusal != nil {
			return nil
		}
		refusal = &domain.QuotaRefusal{Window: event.Window, ResetsAt: event.ResetsAt}
	}
	if refusal == nil || refusal.Validate() != nil {
		return nil
	}
	return refusal
}

func decodeClaudeRateLimitEvent(line []byte) (ClaudeRateLimitEvent, bool) {
	var record struct {
		Info *struct {
			RateLimitType *string `json:"rateLimitType"`
			Status        *string `json:"status"`
			ResetsAt      *int64  `json:"resetsAt"`
		} `json:"rate_limit_info"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		line, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil || record.Info == nil || record.Info.RateLimitType == nil || record.Info.Status == nil {
		return ClaudeRateLimitEvent{}, false
	}
	event := ClaudeRateLimitEvent{Window: *record.Info.RateLimitType, Status: *record.Info.Status}
	if seconds := record.Info.ResetsAt; seconds != nil {
		if *seconds <= 0 || *seconds > maxUnixResetSeconds {
			return ClaudeRateLimitEvent{}, false
		}
		event.ResetsAt = new(time.Unix(*seconds, 0).UTC())
	}
	return event, true
}

const ClaudeFableWindow = "seven_day_overage_included"

const claudeModelScopedKey = "model_scoped"

func decodeClaudeUsageAnswer(line []byte) ([]ClaudeUsageWindow, bool) {
	var record struct {
		Response struct {
			Subtype  string `json:"subtype"`
			Response *struct {
				RateLimitsAvailable *bool                      `json:"rate_limits_available"`
				RateLimits          map[string]json.RawMessage `json:"rate_limits"`
			} `json:"response"`
		} `json:"response"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		line, &record, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return nil, false
	}
	switch record.Response.Subtype {
	case "error":
		return []ClaudeUsageWindow{}, true
	case "success":
	default:
		return nil, false
	}
	answer := record.Response.Response
	if answer == nil {
		return nil, false
	}
	if answer.RateLimitsAvailable != nil && !*answer.RateLimitsAvailable {
		return []ClaudeUsageWindow{}, true
	}
	windows := make([]ClaudeUsageWindow, 0, len(answer.RateLimits))
	for name, raw := range answer.RateLimits {
		if name == claudeModelScopedKey {
			window, found, ok := decodeClaudeFableWindow(raw)
			if !ok {
				return nil, false
			}
			if found {
				windows = append(windows, window)
			}
			continue
		}
		var limit *claudeUsageLimit
		if err := strictjson.DecodeAllowingUnknownFields(
			raw, &limit, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
		); err != nil || limit == nil || limit.Utilization == nil {
			return nil, false
		}
		window, ok := claudeUsageWindow(name, *limit.Utilization, limit.ResetsAt)
		if !ok {
			return nil, false
		}
		windows = append(windows, window)
	}
	slices.SortFunc(windows, func(a, b ClaudeUsageWindow) int { return strings.Compare(a.Window, b.Window) })
	return windows, true
}

type claudeUsageLimit struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

func decodeClaudeFableWindow(raw json.RawMessage) (window ClaudeUsageWindow, found, ok bool) {
	var entries []struct {
		DisplayName string   `json:"display_name"`
		Utilization *float64 `json:"utilization"`
		ResetsAt    *string  `json:"resets_at"`
	}
	if err := strictjson.DecodeAllowingUnknownFields(
		raw, &entries, strictjson.RejectInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		return ClaudeUsageWindow{}, false, false
	}
	if len(entries) != 1 || !namesFable(entries[0].DisplayName) || entries[0].Utilization == nil {
		return ClaudeUsageWindow{}, false, true
	}
	window, ok = claudeUsageWindow(ClaudeFableWindow, *entries[0].Utilization, entries[0].ResetsAt)
	return window, ok, ok
}

func namesFable(displayName string) bool {
	name := strings.ToLower(displayName)
	return name == "fable" || strings.HasPrefix(name, "fable ")
}

func claudeUsageWindow(name string, utilization float64, resetsAt *string) (ClaudeUsageWindow, bool) {
	share := math.Round(utilization)
	if share < 0 || share > 100 {
		return ClaudeUsageWindow{}, false
	}
	window := ClaudeUsageWindow{Window: name, UsedPercent: int(share)}
	if resetsAt != nil {
		resets, err := time.Parse(time.RFC3339Nano, *resetsAt)
		if err != nil {
			return ClaudeUsageWindow{}, false
		}
		window.ResetsAt = new(resets.UTC())
	}
	return window, true
}
