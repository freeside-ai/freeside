package macverify

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type Confinement string

const (
	ConfinementSandboxNetwork   Confinement = "sandbox_network"
	ConfinementPacketFilter     Confinement = "packet_filter"
	ConfinementWriteConfinement Confinement = "write_confinement"
	ConfinementHomeReset        Confinement = "home_reset"
)

var AllConfinements = []Confinement{
	ConfinementSandboxNetwork, ConfinementPacketFilter, ConfinementWriteConfinement, ConfinementHomeReset,
}

func (c Confinement) valid() bool {
	switch c {
	case ConfinementSandboxNetwork, ConfinementPacketFilter, ConfinementWriteConfinement, ConfinementHomeReset:
		return true
	default:
		return false
	}
}

var ErrConformance = errors.New("macverify: confinement unproven")

type ConformanceFailure struct {
	Confinement Confinement
	Slot        string
	Reason      string
}

func (e *ConformanceFailure) Error() string {
	if e.Slot == "" {
		return fmt.Sprintf("macverify: %s confinement unproven: %s", e.Confinement, e.Reason)
	}
	return fmt.Sprintf("macverify: slot %s failed the %s confinement: %s", e.Slot, e.Confinement, e.Reason)
}

func (e *ConformanceFailure) Unwrap() error { return ErrConformance }

type ConformanceRecorder interface {
	RecordBackendConformance(ctx context.Context, record domain.BackendConformance) error
}
