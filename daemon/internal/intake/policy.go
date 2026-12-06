package intake

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	PolicyRunWIPCap     = "budgets.run_wip_cap"
	PolicyInitiatorMode = "initiator.mode"

	MaxRunWIPCap = 1024
)

var (
	ErrIntakePolicyMissing   = errors.New("intake policy key is missing")
	ErrIntakePolicyMalformed = errors.New("intake policy key is malformed")
)

type IntakePolicy struct {
	WIPCap         int
	Mode           domain.InitiatorMode
	ModeProvenance domain.ProvenanceSource
}

func ParseIntakePolicy(resolved domain.ResolvedPolicy) (IntakePolicy, error) {
	if err := resolved.Validate(); err != nil {
		return IntakePolicy{}, fmt.Errorf("intake policy: %w", err)
	}
	keys := make(map[string]domain.PolicyKey, len(resolved.Keys))
	for _, key := range resolved.Keys {
		keys[key.Key] = key
	}
	wipCap, err := ParseTaskWIPCap(resolved)
	if err != nil {
		return IntakePolicy{}, err
	}
	modeKey, ok := keys[PolicyInitiatorMode]
	if !ok {
		return IntakePolicy{}, fmt.Errorf("%w: %s", ErrIntakePolicyMissing, PolicyInitiatorMode)
	}
	mode := domain.InitiatorMode(modeKey.Value)
	if !slices.Contains(domain.AllInitiatorModes, mode) {
		return IntakePolicy{}, fmt.Errorf("%w: %s value %q",
			ErrIntakePolicyMalformed, PolicyInitiatorMode, modeKey.Value)
	}
	return IntakePolicy{
		WIPCap:         wipCap,
		Mode:           mode,
		ModeProvenance: modeKey.Provenance.Source,
	}, nil
}

func ParseTaskWIPCap(resolved domain.ResolvedPolicy) (int, error) {
	if err := resolved.Validate(); err != nil {
		return 0, err
	}
	for _, key := range resolved.Keys {
		if key.Key != PolicyRunWIPCap {
			continue
		}
		cap, err := strconv.Atoi(key.Value)
		if err != nil || cap < 1 || cap > MaxRunWIPCap {
			return 0, fmt.Errorf("%w: %s must be an integer in [1, %d]", ErrIntakePolicyMalformed, PolicyRunWIPCap, MaxRunWIPCap)
		}
		return cap, nil
	}
	return 0, fmt.Errorf("%w: %s", ErrIntakePolicyMissing, PolicyRunWIPCap)
}

func (p IntakePolicy) AutoStartAuthorized() bool {
	return p.Mode == domain.InitiatorModeAutoStart && p.ModeProvenance == domain.ProvenanceOverride
}

func (p IntakePolicy) EffectiveMode() domain.InitiatorMode {
	if p.AutoStartAuthorized() {
		return domain.InitiatorModeAutoStart
	}
	return domain.InitiatorModePropose
}

func (p IntakePolicy) Downgraded() bool {
	return p.Mode == domain.InitiatorModeAutoStart && !p.AutoStartAuthorized()
}

func (p IntakePolicy) WIPCapExhausted(wipTasks int) bool {
	return wipTasks >= p.WIPCap
}

type OriginEvidence struct {
	FiledByDaemon            bool
	RepositoryMayHaveFilings bool
}

func (e OriginEvidence) DemotesAutoStart() bool {
	return e.FiledByDaemon || e.RepositoryMayHaveFilings
}
