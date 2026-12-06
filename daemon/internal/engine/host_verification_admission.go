package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
)

type HostVerificationAdmission struct {
	InvocationID               domain.InvocationID
	RunID                      domain.RunID
	Backend                    string
	Capabilities               domain.CapabilitySnapshot
	BackendConfigurationDigest domain.Digest
	OperatingMode              domain.OperatingMode
	AdmittedAt                 time.Time
}

var ErrHostVerificationNotAdmissible = errors.New("host verification is not admissible")

type HostVerificationRefusal struct {
	InvocationID domain.InvocationID
	Reason       string
	Missing      []exec.Capability
	cause        error
}

func (r *HostVerificationRefusal) Error() string {
	if r.cause != nil {
		return fmt.Sprintf("host verification %s: %s: %v", r.InvocationID, r.Reason, r.cause)
	}
	return fmt.Sprintf("host verification %s: %s", r.InvocationID, r.Reason)
}

func (r *HostVerificationRefusal) Unwrap() []error {
	if r.cause == nil {
		return []error{ErrHostVerificationNotAdmissible}
	}
	return []error{ErrHostVerificationNotAdmissible, r.cause}
}

func WithHostVerificationAdmission(
	backend exec.ConfigurationBoundBackend, newRoom func() (verify.Room, error),
) Option {
	return func(e *Engine) error {
		if backend == nil {
			return errors.New("with host verification admission: nil backend")
		}
		if newRoom == nil {
			return errors.New("with host verification admission: nil room constructor")
		}
		if backend.Name() != string(domain.BackendCredentialFreeHostVerification) {
			return fmt.Errorf("with host verification admission: backend %q is not the %q class",
				backend.Name(), domain.BackendCredentialFreeHostVerification)
		}
		e.hostVerification = backend
		e.newHostVerificationRoom = newRoom
		return nil
	}
}

func (e *Engine) admitHostVerification(
	ctx context.Context, task productionPublicationTask,
) (HostVerificationAdmission, error) {
	invocationID := task.verificationInvocationID()
	refuse := func(reason string, cause error) (HostVerificationAdmission, error) {
		return HostVerificationAdmission{}, &HostVerificationRefusal{
			InvocationID: invocationID, Reason: reason, cause: cause,
		}
	}
	if e.hostVerification == nil {
		return refuse("no host verification backend is configured", nil)
	}
	if e.admission == nil {
		return refuse("admission is not configured", nil)
	}
	if role, ok := wardInvocationRole(task.RunID, invocationID); ok {
		return refuse(fmt.Sprintf("invocation runs the ward role %s", role), nil)
	}
	if !ownVerificationInvocation(task) {
		return refuse(fmt.Sprintf("invocation is not one of run %s's verifications", task.RunID),
			domain.ErrParentKeyMismatch)
	}

	backend := e.hostVerification
	mode := e.admission.environment.OperatingMode
	switch mode {
	case domain.ModeAttendedDev, domain.ModeUnattended:
	default:
		return refuse(fmt.Sprintf("operating mode %q", mode), domain.ErrInvalidOperatingMode)
	}
	digest := backend.ConfigurationDigest()
	floor, err := domain.RequiredCapabilities(mode, domain.BackendCredentialFreeHostVerification, nil)
	if err != nil {
		return refuse("operating mode has no host verification minimum", err)
	}
	admitted, err := exec.CheckCapabilities(backend, floor)
	if err != nil {
		var below *exec.CapabilityRefusal
		if errors.As(err, &below) {
			return HostVerificationAdmission{}, &HostVerificationRefusal{
				InvocationID: invocationID,
				Reason:       "executor declaration is below the minimum",
				Missing:      below.Missing,
				cause:        err,
			}
		}
		return refuse("capability check", err)
	}
	capabilities := admitted.Declared.Snapshot()
	if mode == domain.ModeUnattended {
		if !contentaddr.Valid(string(digest)) || digest == domain.UnboundBackendConfigurationDigest {
			return refuse(fmt.Sprintf("executor configuration digest %q is not bound", digest),
				domain.ErrConformanceConfigurationUnbound)
		}
		if err := e.store.Read(ctx, func(tx *store.ReadTx) error {
			return tx.RequireHostVerificationConformant(ctx, digest, capabilities)
		}); err != nil {
			return refuse("executor conformance", err)
		}
	}
	return HostVerificationAdmission{
		InvocationID:               invocationID,
		RunID:                      task.RunID,
		Backend:                    backend.Name(),
		Capabilities:               capabilities,
		BackendConfigurationDigest: digest,
		OperatingMode:              mode,
		AdmittedAt:                 e.admission.now().UTC(),
	}, nil
}

func ownVerificationInvocation(task productionPublicationTask) bool {
	if task.VerificationID == "" {
		return false
	}
	if task.VerificationID == productionVerificationInvocationIDForProducer(task.RunID, task.ProducingInvocationID) {
		return true
	}
	publication := domain.ProductionPublicationInvocationID(task.RunID)
	if successor := task.Successor; successor != nil {
		if successor.RunID != task.RunID {
			return false
		}
		if task.VerificationID == reentryVerificationInvocationID(*successor) &&
			task.PublicationID == successor.PublicationID() {
			return true
		}
		publication = successor.PublicationID()
	}
	return task.PublicationID == publication && task.VerificationID == handoffVerificationInvocationID(task)
}

func (e *Engine) admitHostVerificationRoom(
	ctx context.Context, task productionPublicationTask,
) (verify.Room, HostVerificationAdmission, error) {
	admission, err := e.admitHostVerification(ctx, task)
	if err != nil {
		return nil, HostVerificationAdmission{}, err
	}
	room, err := e.newHostVerificationRoom()
	if err != nil {
		return nil, HostVerificationAdmission{}, &HostVerificationRefusal{
			InvocationID: admission.InvocationID, Reason: "construct the executor's room", cause: err,
		}
	}
	return room, admission, nil
}

func wardInvocationRole(runID domain.RunID, id domain.InvocationID) (domain.RoleName, bool) {
	switch {
	case id == productionInvocationID(runID):
		return domain.RoleImplementer, true
	case domain.HasOperatorFeedbackInvocationPrefix(id):
		return domain.RoleRemediator, true
	}
	if _, ok := remediationRoundForInvocation(runID, id); ok {
		return domain.RoleRemediator, true
	}
	if specRun, ok := domain.SpecificationRunIDFromInvocationID(id); ok && specRun == runID {
		return domain.RoleSpecifier, true
	}
	return "", false
}
