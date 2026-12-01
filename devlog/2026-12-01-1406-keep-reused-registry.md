# A Build Keeps a Retained Registry It Only Reused

Work unit: #3816. Tier A: `daemon/internal/projectimage/apple.go` is a
destructive-cleanup path.

**Decision:** chose to keep a retained project-image registry, and its memory
reservation, whenever a build that found it fails, over deleting it as a
registry the build started. `appleBackend.Publish` used to load the retained
registry's id and token into the variables its deferred cleanup deletes from,
and cleared them only after the registry answered. A registry that took longer
than the readiness wait after its restart, or a build canceled during that
wait, so force-deleted the retained registry and released its reservation.
Every recorded `127.0.0.1:PORT` reference on that port, from every database,
then had nothing to resolve from. The build now reads the retained id and token
into locals, so cleanup owns only a registry this build started. The defect
dates from 513066f8c; the refute-first pass on #1452 found it.

**Kept the reservation for a registry that didn't answer**, over releasing it
on a failed wait. The build found the container and restarted it, so it still
holds memory. If it later goes away, the next build's listing finds no registry
for the port and releases the reservation, and the retirement command (#1452)
releases it when it deletes the registry.

**Accepted cost:** a retained registry that runs but never answers no longer
clears itself. The old cleanup deleted it, so the next build started a fresh
one with empty storage. Now each build on that port fails at the wait until
an operator retires the registry. Chose the visible failure over the silent
loss of every reference recorded on the port.

## Refute-First Findings

- **A registry this build started now leaks on a failure path:** disproved by
  check. Only the branch that runs a new registry assigns the cleanup
  variables, as before; `TestApplePublishCleansRegistryWhenPushFails` still
  passes.
- **Marking the registry reused before the wait changes a failure path:**
  disproved by trace. Its readers, the residue discard and the publication
  lease, are set up after the readiness block, so an early return reaches
  neither.
- **A failed wait leaves a reservation for a container that's gone:** allowed
  by the decision above; the next build or the retirement releases it.
- **The fix holds the port lease past a failed wait:** disproved by check.
  `TestApplePublishKeepsRetainedRegistryWhenWaitFails` takes the lease
  afterward for both a failed and a canceled wait.
- **A fresh-context reviewer** found no blocking defect, and named the
  accepted cost above.
