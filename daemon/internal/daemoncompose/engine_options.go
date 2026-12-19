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
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type ProductionEngine struct {
	Lock               *daemonlock.Lock
	Bound              runnerio.LaunchBound
	Backend            exec.RunnerBackend
	AdmissionFloor     []exec.Capability
	Admission          engine.AdmissionEnvironment
	AdmissionNow       func() time.Time
	Derive             engine.AdmissionDerivation
	ProjectAuthority   engine.ProjectAuthoritySource
	DeliveryValidation func(context.Context, exec.StartSpec) error
	Specification      engine.SpecificationConfig
	Cancellation       engine.TaskCancellationRuntime
	Publication        engine.ProductionPublicationConfig

	SelectImage       engine.ImageSelection
	Inference         *inference.Client
	HealthRefresh     func(context.Context) error
	Logger            *slog.Logger
	UsageSink         engine.ClaudeUsageSink
	HostVerification  *macverify.Backend
	Cordon            *cordon.Backend
	HostConfiguration engine.HostConfiguration
	NamedHosts        []domain.ExecutionHostID
	CordonChecks      engine.CordonedCheckPorts
	Running           *engine.RunningWork
	StartAuthority    func(context.Context, domain.InvocationID, exec.StartSpec) error
	SimulatedWard     bool
}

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
	if len(p.CordonChecks) > 0 {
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
	if p.Running != nil {
		options = append(options, engine.WithRunningWork(p.Running))
	}
	if p.SimulatedWard {
		options = append(options, engine.WithSimulatedWard())
	}
	if p.StartAuthority != nil {
		options = append(options, engine.WithStartAuthorityCheck(p.StartAuthority))
	}
	return options
}
