package runnerio

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type LaunchClass string

const (
	LaunchWriter       LaunchClass = "writer"
	LaunchReview       LaunchClass = "review"
	LaunchVerification LaunchClass = "verification"
	LaunchConformance  LaunchClass = "conformance"
)

var AllLaunchClasses = []LaunchClass{
	LaunchWriter, LaunchReview, LaunchVerification, LaunchConformance,
}

func (c LaunchClass) valid() bool {
	switch c {
	case LaunchWriter, LaunchReview, LaunchVerification, LaunchConformance:
		return true
	default:
		return false
	}
}

type ContainerSize struct {
	CPUs      int `json:"cpus"`
	MemoryMiB int `json:"memory_mib"`
}

var ErrInvalidContainerSize = errors.New("invalid container size")

const MinContainerMemoryMiB = 200

func (s ContainerSize) Validate() error {
	if s.CPUs < 1 || s.MemoryMiB < MinContainerMemoryMiB {
		return fmt.Errorf("%w: %d CPUs and %d MiB; need at least 1 CPU and %d MiB",
			ErrInvalidContainerSize, s.CPUs, s.MemoryMiB, MinContainerMemoryMiB)
	}
	return nil
}

func (s ContainerSize) String() string {
	return fmt.Sprintf("%d CPUs, %d MiB", s.CPUs, s.MemoryMiB)
}

func DefaultLaunchSize(class LaunchClass) ContainerSize {
	switch class {
	case LaunchWriter, LaunchVerification:
		return ContainerSize{CPUs: 4, MemoryMiB: 2048}
	case LaunchReview, LaunchConformance:
		return ContainerSize{CPUs: 4, MemoryMiB: 1024}
	}
	return ContainerSize{}
}

const (
	PolicyWriterCPUs            = "execution.writer_cpus"
	PolicyWriterMemoryMiB       = "execution.writer_memory_mib"
	PolicyVerificationCPUs      = "execution.verification_cpus"
	PolicyVerificationMemoryMiB = "execution.verification_memory_mib"
)

var ErrLaunchSizePolicy = errors.New("launch size policy does not resolve")

type LaunchSizes struct {
	Writer       ContainerSize
	Verification ContainerSize
}

func ResolveLaunchSizes(keys []domain.PolicyKey, bound LaunchBound) (LaunchSizes, error) {
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		if _, dup := values[key.Key]; dup {
			return LaunchSizes{}, fmt.Errorf("%w: key %s appears more than once", ErrLaunchSizePolicy, key.Key)
		}
		values[key.Key] = key.Value
	}
	writer, err := resolveClassSize(values, LaunchWriter, PolicyWriterCPUs, PolicyWriterMemoryMiB)
	if err != nil {
		return LaunchSizes{}, err
	}
	verification, err := resolveClassSize(
		values, LaunchVerification, PolicyVerificationCPUs, PolicyVerificationMemoryMiB,
	)
	if err != nil {
		return LaunchSizes{}, err
	}
	for _, size := range []ContainerSize{writer, verification} {
		if _, err := bound.Reservation(size); err != nil {
			return LaunchSizes{}, fmt.Errorf("%w: %w", ErrLaunchSizePolicy, err)
		}
	}
	return LaunchSizes{Writer: writer, Verification: verification}, nil
}

func resolveClassSize(
	values map[string]string, class LaunchClass, cpusKey, memoryKey string,
) (ContainerSize, error) {
	size := DefaultLaunchSize(class)
	for _, field := range []struct {
		key   string
		value *int
	}{{cpusKey, &size.CPUs}, {memoryKey, &size.MemoryMiB}} {
		raw, ok := values[field.key]
		if !ok {
			continue
		}
		floor := *field.value
		parsed, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(parsed) != raw {
			return ContainerSize{}, fmt.Errorf("%w: %s value %q is not a decimal integer",
				ErrLaunchSizePolicy, field.key, raw)
		}
		if parsed < floor {
			return ContainerSize{}, fmt.Errorf("%w: %s value %d is below the %s default %d",
				ErrLaunchSizePolicy, field.key, parsed, class, floor)
		}
		*field.value = parsed
	}
	return size, nil
}

const RuntimeNone = "none"

var vmOverheadMiB = map[string]int{
	RuntimeNone:             0,
	"apple-container 1.1.0": 256,
}

func VMOverheadMiB(runtimeVersion string) (int, bool) {
	overhead, ok := vmOverheadMiB[runtimeVersion]
	return overhead, ok
}

type LaunchBound struct {
	BudgetMiB      int
	RuntimeVersion string
}

func (b LaunchBound) Budgeted() bool { return b.BudgetMiB > 0 }

func (b LaunchBound) Reservation(size ContainerSize) (int, error) {
	if !b.Budgeted() {
		return 0, nil
	}
	overhead, ok := VMOverheadMiB(b.RuntimeVersion)
	if !ok {
		return 0, &domain.RuntimeOverheadUnknownError{RuntimeVersion: b.RuntimeVersion}
	}
	if size.MemoryMiB+overhead > b.BudgetMiB {
		return 0, &domain.LaunchNeverFitsError{
			SizeMiB: size.MemoryMiB, OverheadMiB: overhead, BudgetMiB: b.BudgetMiB,
		}
	}
	return size.MemoryMiB + overhead, nil
}

func (b LaunchBound) LaunchReservation(
	invocation domain.InvocationID, run domain.RunID, kind domain.LaunchReservationKind, size ContainerSize,
) (domain.LaunchReservation, bool, error) {
	if !b.Budgeted() {
		return domain.LaunchReservation{}, false, nil
	}
	overhead, ok := VMOverheadMiB(b.RuntimeVersion)
	if !ok {
		return domain.LaunchReservation{}, false, &domain.RuntimeOverheadUnknownError{RuntimeVersion: b.RuntimeVersion}
	}
	return domain.LaunchReservation{
		InvocationID: invocation, RunID: run, Kind: kind,
		MemoryMiB: size.MemoryMiB, OverheadMiB: overhead,
	}, true, nil
}

func (b LaunchBound) DaemonReservation(
	id domain.InvocationID, kind domain.LaunchReservationKind, size ContainerSize, vms int,
) (domain.LaunchReservation, bool, error) {
	if !slices.Contains(domain.AllLaunchReservationKinds, kind) || kind.ForRun() || vms < 1 {
		return domain.LaunchReservation{}, false, fmt.Errorf(
			"daemon reservation %s of kind %s for %d VMs: %w", id, kind, vms, domain.ErrInvalidLaunchReservationKind)
	}
	if !b.Budgeted() {
		return domain.LaunchReservation{}, false, nil
	}
	overhead, ok := VMOverheadMiB(b.RuntimeVersion)
	if !ok {
		return domain.LaunchReservation{}, false, &domain.RuntimeOverheadUnknownError{RuntimeVersion: b.RuntimeVersion}
	}
	return domain.LaunchReservation{
		InvocationID: id, Kind: kind, MemoryMiB: size.MemoryMiB * vms, OverheadMiB: overhead * vms,
	}, true, nil
}
