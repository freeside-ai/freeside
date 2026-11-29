package daemoncompose

import (
	"context"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/cordon"
	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/inference"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

// ProductionEngine is the one place a production composition (the Claude
// workflow and the scenario) turns its parts into engine options, so the two
// cannot drift apart unseen: a part one of them leaves out is an explicit
// zero value at its call site.
//
// Contract: the builder passes every value through unchanged and decides
// none of them. Required fields always become their option, nil or not, so
// the engine's own checks still fail startup on a missing part. Optional
// fields (SelectImage, Inference, HealthRefresh, Logger, UsageSink,
// HostVerification, Cordon, CordonChecks, Running, ReadinessGate,
// StartAuthority) become their option only when non-nil, because each of
// those engine options rejects nil; a nil optional field means the part is
// not installed.
type ProductionEngine struct {
	// Required.
	Lock  *daemonlock.Lock
	Bound ward.LaunchBound
	// Backend, AdmissionFloor, Admission, and AdmissionNow together make
	// engine.WithAdmission.
	Backend        exec.RunnerBackend
	AdmissionFloor []exec.Capability
	Admission      engine.AdmissionEnvironment
	AdmissionNow   func() time.Time
	Derive         engine.AdmissionDerivation
	// ProjectAuthority is where the admission and publication gates read
	// a task's project authority (#3209).
	ProjectAuthority   engine.ProjectAuthoritySource
	DeliveryValidation func(context.Context, exec.StartSpec) error
	Specification      engine.SpecificationConfig
	Cancellation       engine.TaskCancellationRuntime
	Publication        engine.ProductionPublicationConfig

	// Optional: nil leaves the option out.
	SelectImage   engine.ImageSelection
	Inference     *inference.Client
	HealthRefresh func(context.Context) error
	Logger        *slog.Logger
	UsageSink     engine.ClaudeUsageSink
	// HostVerification, when set, is the macOS verification executor the
	// engine admits macos_host recipe commands onto.
	HostVerification *macverify.Backend
	// Cordon, when set, is the daemon's host's cordoned writer backend, which
	// admission offers a writer attempt whose resolved class is the cordon.
	Cordon *cordon.Backend
	// HostConfiguration, when set, yields the configuration each class under
	// the cordon runs under on each named host, which admission binds.
	HostConfiguration engine.HostConfiguration
	// NamedHosts are the named hosts a gate is composed for, which admission
	// offers cordoned writers on beside Cordon's.
	NamedHosts []domain.ExecutionHostID
	// CordonChecks, when set, is the port a cordoned self-check runs its
	// commands through, on Cordon's host. It is set only with Cordon.
	CordonChecks engine.CordonedCheckPort
	// Running is the daemon's count of in-process work, which the restart
	// readiness read reports.
	Running *engine.RunningWork
	// ReadinessGate is the project readiness gate, set when the daemon
	// evaluates a project's readiness (#3205).
	ReadinessGate engine.ProjectReadinessGate
	// StartAuthority, when set, is the stage driver's own first
	// start-authority check, which the engine runs outside its pass before
	// Start because it can call GitHub (#3224).
	StartAuthority func(context.Context, domain.InvocationID, exec.StartSpec) error
}

// Options returns the engine Options in the order the Claude workflow has
// always applied them.
func (p ProductionEngine) Options() []engine.Option {
	options := []engine.Option{
		engine.WithDaemonLock(p.Lock),
		engine.WithMachineCapacity(p.Bound),
		engine.WithAdmission(p.Backend, p.AdmissionFloor, p.Admission, p.AdmissionNow),
		engine.WithAdmissionDerivation(p.Derive),
		engine.WithProjectAuthority(p.ProjectAuthority),
	}
	if p.Cordon != nil {
		options = append(options, engine.WithCordonedWriters(
			map[domain.ExecutionHostID]exec.ConfigurationBoundBackend{domain.DaemonHostID: p.Cordon},
		))
	}
	if p.HostConfiguration != nil {
		options = append(options, engine.WithHostConfigurations(p.HostConfiguration))
	}
	if len(p.NamedHosts) > 0 {
		options = append(options, engine.WithNamedHosts(p.NamedHosts))
	}
	if p.CordonChecks != nil {
		options = append(options, engine.WithCordonedChecks(p.CordonChecks))
	}
	if p.SelectImage != nil {
		options = append(options, engine.WithAdmissionImageSelection(p.SelectImage))
	}
	if p.Inference != nil {
		options = append(options, engine.WithInference(p.Inference))
	}
	options = append(options,
		engine.WithProductionDeliveryValidation(p.DeliveryValidation),
		engine.WithSpecification(p.Specification),
		engine.WithTaskCancellationRuntime(p.Cancellation),
		engine.WithProductionPublication(p.Publication),
	)
	if p.HealthRefresh != nil {
		options = append(options, engine.WithUnattendedHealthRefresh(p.HealthRefresh))
	}
	if p.Logger != nil {
		options = append(options, engine.WithLogger(p.Logger))
	}
	if p.UsageSink != nil {
		options = append(options, engine.WithClaudeUsageSink(p.UsageSink))
	}
	if backend := p.HostVerification; backend != nil {
		options = append(options, engine.WithHostVerificationAdmission(backend,
			func() (verify.Room, error) {
				room, err := macverify.NewRoom(backend, macverify.RoomOptions{})
				if err != nil {
					return nil, err
				}
				return room, nil
			}))
	}
	if p.ReadinessGate != nil {
		options = append(options, engine.WithProjectReadinessGate(p.ReadinessGate))
	}
	if p.Running != nil {
		options = append(options, engine.WithRunningWork(p.Running))
	}
	if p.StartAuthority != nil {
		options = append(options, engine.WithStartAuthorityCheck(p.StartAuthority))
	}
	return options
}
