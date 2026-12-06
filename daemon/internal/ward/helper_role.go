package ward

import (
	"context"
	"fmt"
	"time"
)

type helperRole struct {
	spec               ContainerSpec
	label              string
	claim              *objectClaim
	owner              Label
	check              Check
	class              LaunchClass
	timeout            time.Duration
	verify             func(InspectReport) error
	afterStart         func(context.Context) error
	startAttached      func(context.Context) error
	readProof          func(context.Context) ([]byte, error)
	checkProof         func([]byte) error
	journal            func(fingerprint string) error
	recheckStopped     func(InspectReport) error
	wrapRuntimeFailure func(error) error
}

func (o runtimeOps) runHelperRole(ctx context.Context, r helperRole) error {
	if r.verify == nil || r.claim == nil || r.timeout <= 0 {
		return fmt.Errorf("helper role %s is incomplete: it needs an allowlist check, a claim, and a timeout", r.label)
	}
	runtimeFailure := func(err error) error {
		if r.wrapRuntimeFailure == nil {
			return err
		}
		return r.wrapRuntimeFailure(err)
	}
	name := r.spec.Name
	r.claim.attempted = true
	if err := o.rt.CreateContainer(ctx, cloneContainerSpec(r.spec)); err != nil {
		return runtimeFailure(failw(r.check, err, "create %s: %v", r.label, err))
	}
	r.claim.owned = true
	rep, err := o.rt.Inspect(ctx, name)
	if err != nil {
		return runtimeFailure(failw(r.check, err, "inspect %s before execution: %v", r.label, err))
	}
	if err := r.verify(rep); err != nil {
		return err
	}
	r.claim.fingerprint, err = ownedFingerprint(rep.CreationDate, rep.Labels, rep.LabelsObserved, r.owner)
	if err != nil {
		return failw(r.check, err, "%s ownership: %v", r.label, err)
	}
	if r.journal != nil {
		if err := r.journal(r.claim.fingerprint); err != nil {
			return err
		}
	}
	start := func(ctx context.Context) error { return o.rt.StartContainer(ctx, name) }
	if r.startAttached != nil {
		start = r.startAttached
	}
	if err := start(ctx); err != nil {
		return runtimeFailure(failw(r.check, err, "start %s: %v", r.label, err))
	}
	if r.afterStart != nil {
		if err := r.afterStart(ctx); err != nil {
			return err
		}
	}
	if err := o.waitStopped(ctx, name, *r.claim, r.owner, r.timeout); err != nil {
		return runtimeFailure(failw(r.check, err, "%s: %v", r.label, err))
	}
	if err := o.helperStopped(ctx, r.class, r.spec.Size, name); err != nil {
		return err
	}
	if r.recheckStopped != nil {
		stopped, err := o.rt.Inspect(ctx, name)
		if err != nil {
			return runtimeFailure(failw(r.check, err, "inspect stopped %s: %v", r.label, err))
		}
		if err := r.recheckStopped(stopped); err != nil {
			return err
		}
	}
	if r.readProof != nil {
		proof, err := r.readProof(ctx)
		if err != nil {
			return err
		}
		if r.checkProof != nil {
			if err := r.checkProof(proof); err != nil {
				return err
			}
		}
	}
	if err := o.rt.DeleteContainer(ctx, name); err != nil {
		return runtimeFailure(failw(r.check, err, "delete stopped %s: %v", r.label, err))
	}
	if err := o.verifyContainerAbsent(ctx, name, *r.claim, r.owner, r.check); err != nil {
		return err
	}
	*r.claim = objectClaim{}
	return nil
}
