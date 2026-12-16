package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
	"github.com/freeside-ai/freeside/daemon/internal/verify"
	"github.com/freeside-ai/freeside/daemon/internal/ward"
)

func (w *productionPublicationWorkflow) materializeReplay(
	replay ProductionReplay, dir string,
) error {
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o700); err != nil {
		return err
	}
	manifest, err := replay.Manifest.Encode()
	if err != nil || digestProductionBytes(manifest) != replay.ManifestDigest {
		return fmt.Errorf("replay manifest disagrees with export: %w", errors.Join(err, domain.ErrParentKeyMismatch))
	}
	if err := os.WriteFile(filepath.Join(dir, export.ManifestFilename), manifest, 0o600); err != nil {
		return err
	}
	for _, entry := range replay.Manifest.Entries {
		if entry.Kind != export.EntryRegular || entry.BlobOmitted {
			continue
		}
		if entry.Digest == nil {
			return fmt.Errorf("replay manifest entry %q has no durable blob", entry.Path)
		}
		if err := w.materializeBlob(domain.Digest(*entry.Digest), filepath.Join(dir, "blobs", "sha256")); err != nil {
			return fmt.Errorf("materialize replay blob for %q: %w", entry.Path, err)
		}
	}
	if replay.EvidenceManifestDigest != nil {
		evidence, err := replay.Evidence.Encode()
		if err != nil || digestProductionBytes(evidence) != *replay.EvidenceManifestDigest {
			return fmt.Errorf("replay evidence manifest disagrees with export: %w",
				errors.Join(err, domain.ErrParentKeyMismatch))
		}
		if err := os.WriteFile(filepath.Join(dir, export.EvidenceFilename), evidence, 0o600); err != nil {
			return err
		}
		evidenceDir := filepath.Join(dir, export.EvidenceBlobsDirname, "sha256")
		if err := os.MkdirAll(evidenceDir, 0o700); err != nil {
			return err
		}
		for _, entry := range replay.Evidence.Entries {
			if err := w.materializeBlob(domain.Digest(entry.Digest), evidenceDir); err != nil {
				return fmt.Errorf("materialize replay evidence %q: %w", entry.Label, err)
			}
		}
	} else if len(replay.Evidence.Entries) != 0 {
		return fmt.Errorf("replay carries evidence without a manifest digest: %w", domain.ErrParentKeyMismatch)
	}
	if replay.CommitPlanDigest != nil {
		body, err := loadArtifactBlob(w.artifacts, *replay.CommitPlanDigest)
		if err != nil {
			return fmt.Errorf("load durable replay commit plan: %w",
				errors.Join(err, domain.ErrParentKeyMismatch))
		}
		if err := os.WriteFile(filepath.Join(dir, export.CommitPlanFilename), body, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (w *productionPublicationWorkflow) materializeBlob(digest domain.Digest, dir string) error {
	hexDigits, ok := contentaddr.Parse(string(digest))
	if !ok {
		return fmt.Errorf("invalid blob digest %q", digest)
	}
	body, err := loadArtifactBlob(w.artifacts, digest)
	if err != nil {
		return fmt.Errorf("load durable replay blob %s: %w", digest,
			errors.Join(err, domain.ErrParentKeyMismatch))
	}
	return os.WriteFile(filepath.Join(dir, hexDigits), body, 0o600)
}

func digestProductionBytes(body []byte) domain.Digest {
	sum := sha256.Sum256(body)
	return domain.Digest(contentaddr.Format(sum[:]))
}

type unreadableDefaultBranchRecipeError struct {
	commit string
	err    error
}

func (e *unreadableDefaultBranchRecipeError) Error() string {
	return fmt.Sprintf("default branch has no readable verification recipe at commit %s: %v", e.commit, e.err)
}

func (e *unreadableDefaultBranchRecipeError) Unwrap() error { return e.err }

func (w *productionPublicationWorkflow) verificationRoomAndRecipe(
	ctx context.Context, task productionPublicationTask, binding productionBinding, checkoutDir string,
) (ProductionVerificationRoom, []byte, error) {
	if binding.checksOnly() {
		if _, err := binding.boundRecipe(); err != nil {
			return nil, nil, err
		}
		recipe, err := w.readDefaultBranchRecipe(ctx, binding, checkoutDir)
		return nil, recipe, err
	}
	return w.roomAndRecipe(ctx, task, binding, binding.verificationImage())
}

func (w *productionPublicationWorkflow) resolveCordonedCycleRecipe(
	ctx context.Context, binding productionBinding, checkoutDir string,
) (productionBinding, error) {
	binding, err := w.bindMovedMode(ctx, binding)
	if err != nil {
		return productionBinding{}, err
	}
	if !binding.checksOnly() {
		return binding, nil
	}
	binding.cordonedRecipe = ""
	recipe, err := w.readDefaultBranchRecipe(ctx, binding, checkoutDir)
	if err != nil {
		return productionBinding{}, err
	}
	binding.cordonedRecipe = verify.RecipeDigest(recipe)
	return binding, nil
}

func (w *productionPublicationWorkflow) readDefaultBranchRecipe(
	ctx context.Context, binding productionBinding, checkoutDir string,
) ([]byte, error) {
	commit := binding.admission.Base.BaseSHA
	readCtx, cancel := context.WithTimeout(ctx, w.recipeReadTimeout)
	recipe, err := verify.ReadRecipeAtCommit(readCtx, "git", checkoutDir, commit)
	cancel()
	if err != nil {
		if ctx.Err() != nil || !errors.Is(err, verify.ErrRecipeUnreadable) {
			return nil, fmt.Errorf("load default-branch recipe at %s: %w", commit, productionPublicationRetryableError(err))
		}
		return nil, &unreadableDefaultBranchRecipeError{commit: commit, err: err}
	}
	digest := verify.RecipeDigest(recipe)
	if binding.cordonedRecipe != "" && digest != binding.cordonedRecipe {
		return nil, fmt.Errorf("default-branch recipe at %s has digest %s, want %s: %w",
			commit, digest, binding.cordonedRecipe, domain.ErrParentKeyMismatch)
	}
	if w.store != nil {
		observedAt := time.Now().UTC()
		if w.now != nil {
			observedAt = w.now().UTC()
		}
		record := domain.DefaultBranchRecipe{
			RepositoryID: binding.admission.Base.RepositoryID,
			Branch:       binding.admission.Base.BaseRef,
			RecipeDigest: digest,
			CommitSHA:    commit,
			ObservedAt:   observedAt,
		}
		if err := w.store.WriteInternal(ctx, func(tx *store.InternalTx) error {
			return tx.RecordDefaultBranchRecipe(ctx, record)
		}); err != nil {
			return nil, fmt.Errorf("record default-branch recipe at %s: %w", commit, err)
		}
	}
	return recipe, nil
}

type verificationRoomSet struct {
	rooms  map[verify.ExecutionClass]verify.Room
	checks *domain.CordonedCheckAdmission
}

func (w *productionPublicationWorkflow) verificationRooms(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	imageRoom verify.Room, recipe []byte, changes []importer.Change, workspaceSHA string,
) (verificationRoomSet, error) {
	checksOnly := binding.checksOnly()
	set := verificationRoomSet{rooms: map[verify.ExecutionClass]verify.Room{}}
	routed := verify.AllExecutionClasses
	if !checksOnly {
		set.rooms[verify.ClassProjectImage] = placeRoom(imageRoom, wardPlacement)
		routed = []verify.ExecutionClass{verify.ClassMacOSHost}
	}
	parsed, err := verify.ParseRecipe(recipe)
	if err != nil && checksOnly {
		return verificationRoomSet{}, fmt.Errorf("recipe on the default branch at %s: %w", binding.admission.Base.BaseSHA, err)
	}
	runs := func(class verify.ExecutionClass) bool { return parsed.RunsClass(class, changes) }
	if err != nil || !slices.ContainsFunc(routed, runs) {
		return set, nil
	}
	route, class, macOSOnSlots, err := w.candidateRoute(ctx, task, binding)
	if err != nil {
		return verificationRoomSet{}, verificationGateError(ctx, err)
	}
	switch route {
	case routeSlotExecutor:
		if err := w.settleOtherChecks(ctx, task, class); err != nil {
			return verificationRoomSet{}, err
		}
		room, err := w.slotExecutorRoom(ctx, task)
		if err != nil {
			return verificationRoomSet{}, err
		}
		set.rooms[verify.ClassMacOSHost] = room
		return set, nil
	case routeSelfCheck, routeUncordonedCheck:
		checked := routed
		if macOSOnSlots {
			checked = []verify.ExecutionClass{verify.ClassProjectImage}
		}
		if checksOnly {
			skips := parsed.Skips(changes)
			for i, command := range parsed.Commands {
				if command.History && skips[i] == nil && slices.Contains(checked, command.Class) {
					return verificationRoomSet{}, &selfCheckHistoryRefused{
						argv0: command.Argv[0], projectImage: binding.recipeBinding == nil,
					}
				}
			}
		}
		if !slices.ContainsFunc(checked, runs) {
			class = ""
		}
		if err := w.settleOtherChecks(ctx, task, class); err != nil {
			return verificationRoomSet{}, err
		}
		if class != "" {
			admission, err := w.admitChecks(ctx, task, class, len(parsed.Commands), checksFillTwoLanes(parsed, changes, checked))
			if err != nil {
				return verificationRoomSet{}, err
			}
			room, err := newCordonedCheckRoom(w.cordonedChecks, admission, binding, workspaceSHA, parsed, changes, checked...)
			if err != nil {
				return verificationRoomSet{}, &verificationReservationRefused{
					invocationID: admission.InvocationID,
					err:          productionPublicationRetryableError(errors.Join(errCordonedCheckUnavailable, err)),
				}
			}
			for _, class := range checked {
				set.rooms[class] = room
			}
			set.checks = &admission
		}
		if macOSOnSlots && runs(verify.ClassMacOSHost) {
			room, err := w.slotExecutorRoom(ctx, task)
			if err != nil {
				if releaseErr := w.releaseRoomChecks(ctx, set); releaseErr != nil {
					return verificationRoomSet{}, errors.Join(err, releaseErr)
				}
				return verificationRoomSet{}, err
			}
			set.rooms[verify.ClassMacOSHost] = room
		}
		return set, nil
	case routeHold:
		return verificationRoomSet{}, &verificationReservationRefused{
			invocationID: task.verificationInvocationID(),
			err: productionPublicationRetryableError(fmt.Errorf(
				"run %s has a writer of a class no verification room is named for: %w",
				task.RunID, errCordonedCheckUnavailable)),
		}
	}
	return verificationRoomSet{}, fmt.Errorf("verification route %q", route)
}

func checksFillTwoLanes(recipe verify.Recipe, changes []importer.Change, checked []verify.ExecutionClass) bool {
	skips := recipe.Skips(changes)
	applicable := 0
	for i, command := range recipe.Commands {
		if skips[i] != nil {
			continue
		}
		if !slices.Contains(checked, command.Class) {
			return false
		}
		applicable++
	}
	return applicable >= 2
}

func verificationGateError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return productionPublicationRetryableError(ctxErr)
	}
	if productionPublicationStateContradiction(err) {
		return err
	}
	return productionPublicationRetryableError(err)
}

func (w *productionPublicationWorkflow) slotExecutorRoom(
	ctx context.Context, task productionPublicationTask,
) (verify.Room, error) {
	if w.hostVerificationRoom == nil {
		return nil, &hostVerificationUnavailable{refusal: &HostVerificationRefusal{
			InvocationID: task.verificationInvocationID(), Reason: "no host verification backend is configured",
		}}
	}
	room, admission, err := w.hostVerificationRoom(ctx, task)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, productionPublicationRetryableError(ctxErr)
		}
		if productionPublicationRetryableFailure(err) {
			return nil, productionPublicationRetryableError(err)
		}
		return nil, &hostVerificationUnavailable{refusal: err}
	}
	if w.logger != nil {
		w.logger.Info("host verification admitted",
			"run_id", admission.RunID, "invocation_id", admission.InvocationID,
			"backend", admission.Backend, "configuration_digest", admission.BackendConfigurationDigest,
			"operating_mode", admission.OperatingMode)
	}
	return &hostSlotsRoom{Room: room}, nil
}

func (w *productionPublicationWorkflow) settleOtherChecks(
	ctx context.Context, task productionPublicationTask, class domain.RunnerBackendClass,
) error {
	invocation := task.verificationInvocationID()
	held := func() (domain.CordonedCheckAdmission, bool, error) {
		admission, open, err := w.openChecks(ctx, invocation)
		return admission, open && admission.IsolationClass != class, err
	}
	admission, other, err := held()
	if err == nil && other {
		if err = w.releaseCordonedChecks(ctx, admission); err == nil {
			_, other, err = held()
		}
	}
	if err != nil {
		return verificationGateError(ctx, err)
	}
	if other {
		return &verificationReservationRefused{
			invocationID: invocation,
			err: productionPublicationRetryableError(checkUnavailable(invocation, fmt.Sprintf(
				"its %s checks on host %s have no proven end", admission.IsolationClass, admission.ExecutionHostID), nil)),
		}
	}
	if class != "" {
		return nil
	}
	waiting := false
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		if _, _, waiting, err = tx.LaunchWait(ctx, invocation); err != nil || waiting {
			return err
		}
		waiting, err = checkHoldRecorded(ctx, tx, task.RunID, invocation)
		return err
	}); err != nil {
		return verificationGateError(ctx, err)
	}
	if !waiting {
		return nil
	}
	if err := w.store.Write(ctx, func(tx *store.WriteTx) error {
		if err := tx.LeaveLaunchWait(ctx, invocation); err != nil {
			return err
		}
		return clearCheckHold(ctx, tx, task.RunID, invocation)
	}); err != nil {
		return verificationGateError(ctx, err)
	}
	return nil
}

func (w *productionPublicationWorkflow) openChecks(
	ctx context.Context, invocation domain.InvocationID,
) (domain.CordonedCheckAdmission, bool, error) {
	var (
		admission domain.CordonedCheckAdmission
		found     bool
	)
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		admission, found, err = tx.CordonedCheckAdmission(ctx, invocation)
		return err
	})
	return admission, found && admission.EndedAt == nil, err
}

func (w *productionPublicationWorkflow) admitChecks(
	ctx context.Context, task productionPublicationTask, class domain.RunnerBackendClass, commands int,
	secondPlace bool,
) (domain.CordonedCheckAdmission, error) {
	invocation := task.verificationInvocationID()
	if w.admitCordonedCheck == nil || w.admitUncordonedCheck == nil {
		return domain.CordonedCheckAdmission{}, &verificationReservationRefused{
			invocationID: invocation, err: productionPublicationRetryableError(
				checkUnavailable(invocation, "admission is not configured", nil)),
		}
	}
	var (
		admission domain.CordonedCheckAdmission
		err       error
	)
	if class.Uncordoned() {
		admission, err = w.admitUncordonedCheck(ctx, task, class, commands)
	} else {
		admission, err = w.admitCordonedCheck(ctx, task, commands, secondPlace)
	}
	var refusal *uncordonedCheckRefused
	if class.Uncordoned() && !errors.As(err, &refusal) {
		if releaseErr := releaseProductionQuarantine(
			ctx, w.store, w.attention, uncordonedCheckRefusedPrefix, task.RunID); releaseErr != nil {
			return domain.CordonedCheckAdmission{}, errors.Join(err, releaseErr)
		}
	}
	if err == nil {
		if w.logger != nil {
			w.logger.Info("verification checks admitted",
				"run_id", admission.RunID, "invocation_id", admission.InvocationID, "class", admission.IsolationClass,
				"host", admission.ExecutionHostID, "configuration_digest", admission.BackendConfigurationDigest,
				"operating_mode", admission.OperatingMode, "places", admission.Places)
		}
		return admission, nil
	}
	if !errors.Is(err, domain.ErrCordonedLaunchCap) && !errors.Is(err, errCordonedCheckUnavailable) {
		return domain.CordonedCheckAdmission{}, verificationGateError(ctx, err)
	}
	refused := &verificationReservationRefused{invocationID: invocation, err: productionPublicationRetryableError(err)}
	if orderErr := recordLaunchOrder(ctx, w.store, w.attention, task.RunID, invocation, err, w.now().UTC()); orderErr != nil {
		return domain.CordonedCheckAdmission{}, errors.Join(refused, orderErr)
	}
	if class.Uncordoned() || errors.Is(err, store.ErrCordonedCheckProofLost) {
		held, open, err := w.openChecks(ctx, invocation)
		if err == nil && open {
			err = w.releaseCordonedChecks(ctx, held)
		}
		if err != nil {
			return domain.CordonedCheckAdmission{}, errors.Join(refused, err)
		}
	}
	return domain.CordonedCheckAdmission{}, refused
}

type selfCheckHistoryRefused struct {
	argv0        string
	projectImage bool
}

func (e *selfCheckHistoryRefused) Error() string {
	if e.projectImage {
		return fmt.Sprintf("recipe command %q asks for git history, which a check launch can't give: "+
			"in cordoned mode the command runs as one", e.argv0)
	}
	return fmt.Sprintf("recipe command %q asks for git history, which a project with no project image can't give: "+
		"its commands run as check launches", e.argv0)
}

func (e *selfCheckHistoryRefused) remedy() string {
	if e.projectImage {
		return "Remove \"history\" from the command in .freeside/verify.json, " +
			"or put the task in ward mode with freesided task-execution-mode"
	}
	return "Remove \"history\" from the command in .freeside/verify.json, or give the project a project image"
}

func selfCheckHistoryRefusedLine(refused *selfCheckHistoryRefused) string {
	return fmt.Sprintf("History refused: %s.", refused.Error())
}

func selfCheckHistoryRefusedVerification(
	task productionPublicationTask, binding productionBinding, headSHA string,
	refused *selfCheckHistoryRefused, approvedRecipes map[domain.Digest]bool,
) (verify.Result, error) {
	content := fmt.Sprintf(
		"%s\n\n"+
			"Freeside did not verify candidate %s. No verification command ran.\n\n"+
			"%s, then rerun the work.\n",
		selfCheckHistoryRefusedLine(refused), headSHA, refused.remedy())
	recipe, err := binding.boundRecipe()
	if err != nil {
		return verify.Result{}, err
	}
	evidence, err := daemonVerificationEvidence(task.verificationInvocationID(), headSHA, recipe,
		content, binding.export.RecordedAt, approvedRecipes)
	if err != nil {
		return verify.Result{}, err
	}
	return verify.Result{
		HeadSHA: headSHA, RecipeDigest: recipe, Outcome: verify.OutcomeFailed,
		Evidence: []verify.Evidence{evidence},
	}, nil
}

type hostVerificationUnavailable struct {
	refusal error
}

func (e *hostVerificationUnavailable) Error() string {
	return fmt.Sprintf("recipe names execution class %s: %v", verify.ClassMacOSHost, e.refusal)
}

func (e *hostVerificationUnavailable) Unwrap() error { return e.refusal }

func hostVerificationRefusedLine(unavailable *hostVerificationUnavailable) string {
	return fmt.Sprintf("Host verification refused: the recipe names execution class %s, and no macOS verification executor was admitted for this job (%v).",
		verify.ClassMacOSHost, unavailable.refusal)
}

func hostVerificationRefusedVerification(
	task productionPublicationTask,
	binding productionBinding,
	headSHA string,
	unavailable *hostVerificationUnavailable,
	approvedRecipes map[domain.Digest]bool,
) (verify.Result, error) {
	content := fmt.Sprintf(
		"%s\n\n"+
			"Freeside did not verify candidate %s. No verification command ran.\n\n"+
			"Configure and prove the executor (freesided -macverify-root and -run-conformance), then rerun the work.\n",
		hostVerificationRefusedLine(unavailable), headSHA)
	recipe, err := binding.boundRecipe()
	if err != nil {
		return verify.Result{}, err
	}
	evidence, err := daemonVerificationEvidence(task.verificationInvocationID(), headSHA, recipe,
		content, binding.export.RecordedAt, approvedRecipes)
	if err != nil {
		return verify.Result{}, err
	}
	return verify.Result{
		HeadSHA: headSHA, RecipeDigest: recipe, Outcome: verify.OutcomeFailed,
		Evidence: []verify.Evidence{evidence},
	}, nil
}

func reentryHostVerificationRefusedReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	var unavailable *hostVerificationUnavailable
	if !errors.As(err, &unavailable) {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because pull request head %s could not be verified against base %s: %s No verification command ran. Configure and prove the executor, then rerun the work.",
		task.HeadSHA, baseSHA, hostVerificationRefusedLine(unavailable)), true
}

func reentryHistoryRefusedReason(
	task productionPublicationTask, baseSHA string, err error,
) (string, bool) {
	var refused *selfCheckHistoryRefused
	if !errors.As(err, &refused) {
		return "", false
	}
	return fmt.Sprintf(
		"Readiness re-entry stopped because pull request head %s could not be verified against base %s: %s No verification command ran. %s, then rerun the work.",
		task.HeadSHA, baseSHA, selfCheckHistoryRefusedLine(refused), refused.remedy()), true
}

func (w *productionPublicationWorkflow) reserveVerification(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
) (end func(), err error) {
	id := task.verificationInvocationID()
	began, err := w.running.BeginUnlessDraining(ctx, w.store, domain.RestartBlockerVerificationJob, InvocationWork(id))
	if store.NewWorkClosed(err) {
		return nil, &verificationReservationRefused{invocationID: id, err: productionPublicationRetryableError(
			fmt.Errorf("start verification: %w", err))}
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			began()
		}
	}()
	if binding.checksOnly() {
		return began, nil
	}
	bound, err := currentLaunchBound(ctx, w.store, w.launchBound)
	if err != nil {
		return nil, err
	}
	if !bound.Budgeted() {
		return began, nil
	}
	sizes, err := runnerio.ResolveLaunchSizes(binding.resolvedPolicy.Keys, runnerio.LaunchBound{})
	if err != nil {
		return nil, fmt.Errorf("resolve verification size: %w", err)
	}
	now := w.now().UTC()
	reservation, _, err := bound.LaunchReservation(
		id, task.RunID, domain.ReservationVerification, sizes.Verification)
	var waited bool
	if err == nil {
		err = w.store.Write(ctx, func(tx *store.WriteTx) error {
			if err := requireTaskExecutionOpen(ctx, &tx.ReadTx, task.RunID); err != nil {
				return err
			}
			gate, err := launchBoundAt(ctx, &tx.ReadTx, w.launchBound)
			if err != nil {
				return err
			}
			if err := tx.RequireMachineCapacity(ctx, gate.BudgetMiB, reservation, now); err != nil {
				return err
			}
			hold, present, err := tx.GetRunHold(ctx, task.RunID)
			if err != nil {
				return err
			}
			waited = present && hold.Reason == domain.HoldMachineCapacity
			return tx.ClearRunHoldCause(ctx, task.RunID, domain.HoldMachineCapacity)
		})
	}
	if errors.Is(err, domain.ErrMachineCapacity) {
		if orderErr := recordLaunchOrder(ctx, w.store, w.attention, task.RunID, id, err, now); orderErr != nil {
			return nil, errors.Join(err, orderErr)
		}
		return nil, &verificationReservationRefused{invocationID: id, err: productionPublicationRetryableError(
			fmt.Errorf("reserve verification memory: %w", err))}
	}
	if launchMemoryRefusal(err) {
		return nil, &verificationReservationRefused{invocationID: id, err: productionPublicationRetryableError(
			fmt.Errorf("reserve verification memory: %w", err))}
	}
	if err != nil {
		return nil, err
	}
	if waited {
		w.holdPace.forget("hold:" + string(task.RunID))
	}
	if err := releaseProductionQuarantine(ctx, w.store, w.attention, launchMemoryRefusedPrefix, task.RunID); err != nil {
		return nil, err
	}
	return began, nil
}

type verificationReservationRefused struct {
	invocationID domain.InvocationID
	err          error
}

func (e *verificationReservationRefused) Error() string { return e.err.Error() }
func (e *verificationReservationRefused) Unwrap() error { return e.err }

func (w *productionPublicationWorkflow) releaseVerification(
	ctx context.Context, task productionPublicationTask, run domain.Run, roomErr error,
) error {
	ctx = context.WithoutCancel(ctx)
	bound, err := currentLaunchBound(ctx, w.store, w.launchBound)
	if err != nil || !bound.Budgeted() {
		return err
	}
	invocation := task.verificationInvocationID()
	if errors.Is(roomErr, projectimage.ErrContainerAbsenceUnproven) && w.rebuild != nil {
		w.rebuild.markLaneUnproven(invocation)
	}
	if w.proveVerificationAbsent != nil {
		proofCtx, cancel := context.WithTimeout(ctx, ward.VerificationCleanupTimeout)
		err := w.proveVerificationAbsent(proofCtx, run, invocation)
		cancel()
		if errors.Is(err, ward.ErrVerificationAbsenceUnproven) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("prove verification absent: %w", err)
		}
	} else if errors.Is(roomErr, ward.ErrVerificationAbsenceUnproven) {
		return nil
	}
	if errors.Is(roomErr, macverify.ErrAbsenceUnproven) ||
		errors.Is(roomErr, projectimage.ErrContainerAbsenceUnproven) {
		return nil
	}
	if w.rebuild != nil && w.rebuild.laneBuildUnproven(invocation) {
		if err := w.rebuild.proveLaneBuildGoneOutsideGate(ctx, invocation); err != nil {
			if w.logger != nil {
				w.logger.Warn("verification memory kept: a lane build's containers are not proved gone",
					"invocation", invocation, "error", err)
			}
			return nil
		}
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.ReleaseVerificationReservation(ctx, invocation, w.now().UTC())
	})
}

func (w *productionPublicationWorkflow) releaseRoomChecks(ctx context.Context, rooms verificationRoomSet) error {
	if rooms.checks == nil {
		return nil
	}
	return w.releaseCordonedChecks(ctx, *rooms.checks)
}

func (w *productionPublicationWorkflow) roomAndRecipe(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	image domain.ProjectImage,
) (ProductionVerificationRoom, []byte, error) {
	sizes, err := runnerio.ResolveLaunchSizes(binding.resolvedPolicy.Keys, runnerio.LaunchBound{})
	if err != nil {
		return nil, nil, fmt.Errorf("resolve verification size: %w", err)
	}
	var room ProductionVerificationRoom
	if w.newBoundRoom != nil {
		room, err = w.newBoundRoom(image, sizes.Verification, binding.run, task.verificationInvocationID())
	} else {
		room, err = w.newRoom(image, sizes.Verification)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("construct networkless verification room: %w", err)
	}
	readCtx, cancelRead := context.WithTimeout(ctx, w.recipeReadTimeout)
	recipe, err := room.ReadRecipe(readCtx)
	cancelRead()
	if err != nil {
		return nil, nil, fmt.Errorf(
			"load project-image verification recipe: %w",
			productionPublicationRetryableError(err),
		)
	}
	if len(recipe) > verify.DefaultMaxRecipeBytes {
		return nil, nil, fmt.Errorf(
			"project-image verification recipe exceeds the %d-byte cap",
			verify.DefaultMaxRecipeBytes,
		)
	}
	want, err := binding.boundRecipe()
	if err != nil {
		return nil, nil, err
	}
	if got := verify.RecipeDigest(recipe); got != want {
		return nil, nil, fmt.Errorf(
			"project-image verification recipe digest %s, want %s: %w",
			got, want, domain.ErrParentKeyMismatch,
		)
	}
	return room, recipe, nil
}

func (w *productionPublicationWorkflow) storeVerificationEvidence(
	evidence []verify.Evidence,
) ([]domain.Artifact, error) {
	artifacts := make([]domain.Artifact, len(evidence))
	for index, item := range evidence {
		artifacts[index] = item.Artifact
		if _, err := w.artifacts.Put(item.Artifact.Digest, bytes.NewReader(item.Content)); err != nil {
			return nil, err
		}
		if err := verifyArtifactBlob(w.artifacts, item.Artifact); err != nil {
			return nil, err
		}
	}
	return artifacts, nil
}

func (w *productionPublicationWorkflow) bindFirstCycleImage(
	ctx context.Context, task productionPublicationTask, binding productionBinding,
	imported importer.Result, checkoutDir string,
) (productionBinding, *rebuildRefusal, error) {
	if binding.checksOnly() {
		return binding, nil, nil
	}
	repair, err := w.repairVerification(ctx, binding, binding.admission.Base.BaseSHA)
	if err != nil {
		return productionBinding{}, nil, err
	}
	var refusal *rebuildRefusal
	if repair {
		binding, refusal, err = w.bindRepairVerificationImage(ctx, task, binding, checkoutDir, imported.CommitSHA)
	} else {
		if err := requireProjectImageServesBase(
			ctx, binding.image, checkoutDir, binding.admission.Base.BaseSHA, w.preparationDigest,
		); err != nil {
			if errors.Is(err, domain.ErrProjectImageIncompatible) {
				err = fmt.Errorf("production publication binding disagrees with durable authority: %w",
					errors.Join(domain.ErrParentKeyMismatch, err))
			}
			return productionBinding{}, nil, err
		}
		binding, refusal, err = w.bindVerificationImage(
			ctx, task, binding, checkoutDir, binding.admission.Base.BaseSHA, imported.CommitSHA)
	}
	if err != nil {
		if errors.Is(err, domain.ErrProjectImageIncompatible) {
			err = fmt.Errorf("production publication binding disagrees with durable authority: %w",
				errors.Join(domain.ErrParentKeyMismatch, err))
		}
		return productionBinding{}, nil, err
	}
	return binding, refusal, nil
}

func (w *productionPublicationWorkflow) verifyAndCheckpoint(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	imported importer.Result,
	checkoutDir string,
) (productionVerificationCheckpoint, error) {
	if !binding.checksOnly() || binding.cordonedRecipe == "" {
		var err error
		binding, err = w.resolveCordonedCycleRecipe(ctx, binding, checkoutDir)
		if err != nil {
			return productionVerificationCheckpoint{}, err
		}
	}
	binding, refusal, err := w.bindFirstCycleImage(ctx, task, binding, imported, checkoutDir)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	recipes, err := w.recipes(ctx, task.RunID, binding.checksOnly())
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	var verified verify.Result
	if refusal != nil {
		verified, err = refusedRebuildVerification(task, binding, imported.CommitSHA, *refusal, recipes)
		if err != nil {
			return productionVerificationCheckpoint{}, err
		}
	} else {
		verified, err = w.runVerification(ctx, task, binding, imported, checkoutDir, recipes)
		if err != nil {
			return productionVerificationCheckpoint{}, err
		}
	}
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	if verified.HeadSHA != imported.CommitSHA || verified.RecipeDigest != wantRecipe {
		return productionVerificationCheckpoint{}, fmt.Errorf("verification disagrees with project-image binding: %w",
			domain.ErrParentKeyMismatch)
	}
	artifacts, err := w.storeVerificationEvidence(verified.Evidence)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	commands, err := verificationCommands(task.verificationInvocationID(), task.RunID, verified.Evidence)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	importDigest, err := digestJSON(imported)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(artifacts)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	outcome := domain.VerificationFailed
	if verified.Outcome == verify.OutcomePassed {
		outcome = domain.VerificationPassed
	}
	authorization, err := domain.NewCandidateAuthorization(domain.CandidateAuthorizationInput{
		Repo: binding.admission.Base.Repo, BaseSHA: binding.admission.Base.BaseSHA,
		HeadSHA: imported.CommitSHA, ImportResultDigest: importDigest,
		VerificationRecipeDigest: verified.RecipeDigest,
		EvidenceSnapshotDigest:   evidenceDigest, VerificationOutcome: outcome,
		Findings:           candidateFindings(imported.Findings, verified.Findings, binding.profile.CandidateAutomationChanges),
		TrustProfileDigest: binding.profile.ProfileDigest,
		InvocationID:       task.verificationInvocationID(), CreatedAt: binding.export.RecordedAt,
	})
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	diffStats, err := deriveDiffStats(
		ctx, w.workDir, checkoutDir, authorization.BaseSHA, authorization.HeadSHA,
	)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	reviewGuide, err := resolveReviewGuide(
		ctx, w.workDir, checkoutDir, w.artifacts, imported.Claims, task.ProducingInvocationID,
		authorization.BaseSHA, authorization.HeadSHA,
	)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	checkpoint := productionVerificationCheckpoint{
		Version: productionVerificationVersion,
		TaskKey: task.intentKey(), HeadSHA: task.HeadSHA,
		ProjectImage: binding.verificationImage().ID,
		Imported:     imported, Authorization: authorization, Artifacts: artifacts,
		DiffStats: diffStats, ReviewGuide: reviewGuide,
	}
	comparison, err := w.prepareBaseComparison(task.verificationCheckpointKey(), task, verified.BaseComparison,
		verified.RecipeDigest, recipes, binding.export.RecordedAt)
	if err != nil {
		return productionVerificationCheckpoint{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionBefore); err != nil {
		return productionVerificationCheckpoint{}, err
	}
	if err := w.persistCheckpoint(ctx, task, checkpoint, commands, comparison); err != nil {
		return productionVerificationCheckpoint{}, err
	}
	if err := runDurableTransitionHook(w.transitionHook,
		DurableTransitionVerificationEvidence, DurableTransitionAfter); err != nil {
		return productionVerificationCheckpoint{}, err
	}
	return checkpoint, nil
}

func (w *productionPublicationWorkflow) runVerification(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
	imported importer.Result,
	checkoutDir string,
	recipes map[domain.Digest]bool,
) (verify.Result, error) {
	end, err := w.reserveVerification(ctx, task, binding)
	if err != nil {
		return verify.Result{}, err
	}
	defer end()
	room, recipe, err := w.verificationRoomAndRecipe(ctx, task, binding, checkoutDir)
	if err != nil {
		return verify.Result{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, err))
	}
	rooms, err := w.verificationRooms(ctx, task, binding, room, recipe, imported.Changes, imported.CommitSHA)
	if err != nil {
		if releaseErr := w.releaseVerification(ctx, task, binding.run, nil); releaseErr != nil {
			return verify.Result{}, errors.Join(err, releaseErr)
		}
		var unavailable *hostVerificationUnavailable
		if errors.As(err, &unavailable) {
			return hostVerificationRefusedVerification(task, binding, imported.CommitSHA, unavailable, recipes)
		}
		var history *selfCheckHistoryRefused
		if errors.As(err, &history) {
			return selfCheckHistoryRefusedVerification(task, binding, imported.CommitSHA, history, recipes)
		}
		return verify.Result{}, err
	}
	if err := w.recordVerificationStarted(ctx, task); err != nil {
		return verify.Result{}, errors.Join(err, w.releaseVerification(ctx, task, binding.run, nil),
			w.releaseRoomChecks(ctx, rooms))
	}
	reportStep, endStep := w.verificationProgress.begin(task.RunID, w.clock())
	verified, err := verify.Verify(ctx, checkoutDir, verify.Options{
		HeadSHA: imported.CommitSHA, BaseSHA: binding.admission.Base.BaseSHA,
		InvocationID: task.verificationInvocationID(), RecipeSource: verify.ConfigRecipe(recipe),
		RecipePath:      verify.DefaultRecipePath,
		Rooms:           rooms.rooms,
		ScratchParent:   w.verifyScratchDir,
		ApprovedRecipes: recipes, Changes: imported.Changes,
		BuildCache: w.verificationBuildCache(ctx, binding, checkoutDir, binding.admission.Base.BaseSHA),
		Now:        binding.export.RecordedAt,
		Policy: verify.Policy{ExtraVerificationControlPatterns: slices.Clone(
			binding.profile.ProtectedPaths.ExtraVerificationControlPatterns,
		)},
		Progress: reportStep,
	})
	endStep()
	if releaseErr := errors.Join(w.releaseVerification(ctx, task, binding.run, err),
		w.releaseRoomChecks(ctx, rooms)); releaseErr != nil {
		return verify.Result{}, errors.Join(err, releaseErr)
	}
	if retireErr := w.retireHostSlotsNotice(ctx, task, rooms.rooms, err); retireErr != nil {
		return verify.Result{}, errors.Join(err, retireErr)
	}
	if err != nil {
		if !productionVerificationStateContradiction(err) && !verificationMemoryLimit(err) {
			err = productionPublicationRetryableError(err)
		}
		return verify.Result{}, fmt.Errorf("clean production verification: %w", err)
	}
	return verified, nil
}

func verificationMemoryLimit(err error) bool {
	var limit *ward.MemoryLimitError
	return errors.As(err, &limit) && limit.Class == runnerio.LaunchVerification
}

func productionVerificationStateContradiction(err error) bool {
	return errors.Is(err, verify.ErrRecipeInvalid) ||
		errors.Is(err, verify.ErrRoomUnavailable) ||
		errors.Is(err, verify.ErrRecipeUnreadable) ||
		errors.Is(err, verify.ErrGitPlumbing) ||
		errors.Is(err, verify.ErrUnsupportedRepo) ||
		errors.Is(err, verify.ErrHeadMismatch) ||
		errors.Is(err, verify.ErrBaseMismatch) ||
		errors.Is(err, verify.ErrWorkspaceMismatch) ||
		errors.Is(err, verify.ErrMalformedTree) ||
		errors.Is(err, verify.ErrInvalidOptions) ||
		errors.Is(err, verify.ErrSymlinkEntrypoint) ||
		errors.Is(err, verify.ErrHistoryUnavailable)
}

func (w *productionPublicationWorkflow) persistCheckpoint(
	ctx context.Context,
	task productionPublicationTask,
	checkpoint productionVerificationCheckpoint,
	commands []domain.VerificationCommand,
	comparison *preparedBaseComparison,
) error {
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		for _, artifact := range checkpoint.Artifacts {
			if err := tx.PutArtifact(ctx, artifact); err != nil {
				return err
			}
		}
		if err := tx.RecordVerificationCommands(ctx, commands); err != nil {
			return err
		}
		if err := tx.RecordCandidateAuthorization(ctx, checkpoint.Authorization); err != nil {
			return err
		}
		entry, _, err := tx.RecordInbox(
			ctx, task.verificationCheckpointKey(),
			productionVerificationCheckpointKind, payload,
		)
		if err != nil {
			return err
		}
		if entry.Kind != productionVerificationCheckpointKind || !bytes.Equal(entry.Payload, payload) {
			return fmt.Errorf("production verification checkpoint disagrees with stored row: %w",
				domain.ErrImmutableTransition)
		}
		if err := comparison.persist(ctx, tx); err != nil {
			return err
		}
		return tx.AppendRunMilestone(ctx, verificationResultMilestone(
			task, checkpoint.Authorization.VerificationOutcome, w.now().UTC()))
	})
}

func (w *productionPublicationWorkflow) recordVerificationStarted(
	ctx context.Context, task productionPublicationTask,
) error {
	invocation := task.verificationInvocationID()
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(ctx, domain.RunMilestone{
			RunID: task.RunID, Kind: domain.MilestoneVerificationStarted,
			InvocationID: &invocation, RecordedAt: w.now().UTC(),
		})
	})
}

func (w *productionPublicationWorkflow) recordVerificationStopped(
	ctx context.Context, task productionPublicationTask,
) error {
	return w.store.Write(ctx, func(tx *store.WriteTx) error {
		return tx.AppendRunMilestone(ctx, verificationResultMilestone(task, domain.VerificationFailed, w.now().UTC()))
	})
}

func verificationResultMilestone(
	task productionPublicationTask, outcome domain.VerificationOutcome, at time.Time,
) domain.RunMilestone {
	kind := domain.MilestoneVerificationFailed
	if outcome == domain.VerificationPassed {
		kind = domain.MilestoneVerificationPassed
	}
	invocation := task.verificationInvocationID()
	return domain.RunMilestone{
		RunID: task.RunID, Kind: kind, InvocationID: &invocation, RecordedAt: at,
	}
}

func (w *productionPublicationWorkflow) loadCheckpoint(
	ctx context.Context,
	task productionPublicationTask,
	binding productionBinding,
) (productionVerificationCheckpoint, bool, error) {
	var entry store.QueueEntry
	err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		entry, err = tx.GetInbox(ctx, task.verificationCheckpointKey())
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return productionVerificationCheckpoint{}, false, nil
	}
	if err != nil {
		return productionVerificationCheckpoint{}, false, err
	}
	if entry.Kind != productionVerificationCheckpointKind {
		return productionVerificationCheckpoint{}, false, domain.ErrParentKeyMismatch
	}
	var checkpoint productionVerificationCheckpoint
	if err := strictjson.Decode(
		entry.Payload, &checkpoint, strictjson.TolerateInvalidUTF8, strictjson.NoLimit,
	); err != nil {
		if errors.Is(err, strictjson.ErrTrailingData) {
			return productionVerificationCheckpoint{}, false, fmt.Errorf(
				"production verification checkpoint has trailing content: %w",
				domain.ErrParentKeyMismatch,
			)
		}
		return productionVerificationCheckpoint{}, false, fmt.Errorf(
			"decode durable production verification checkpoint: %w",
			errors.Join(err, domain.ErrParentKeyMismatch),
		)
	}
	importDigest, err := digestJSON(checkpoint.Imported)
	if err != nil {
		return productionVerificationCheckpoint{}, false, err
	}
	evidenceDigest, err := domain.ComputeEvidenceSnapshotDigest(checkpoint.Artifacts)
	if err != nil {
		return productionVerificationCheckpoint{}, false, err
	}
	wantRecipe, err := binding.boundRecipe()
	if err != nil {
		return productionVerificationCheckpoint{}, false, err
	}
	authorization := checkpoint.Authorization
	versionMatches := checkpoint.Version == productionVerificationVersion &&
		checkpoint.HeadSHA == task.HeadSHA
	if !versionMatches ||
		checkpoint.TaskKey != task.intentKey() ||
		checkpoint.ProjectImage != binding.verificationImage().ID || authorization.Validate() != nil ||
		authorization.ValidateAdvisoryStance(binding.profile.CandidateAutomationChanges) != nil ||
		authorization.Repo != binding.admission.Base.Repo ||
		authorization.BaseSHA != binding.admission.Base.BaseSHA ||
		authorization.HeadSHA != task.HeadSHA ||
		authorization.ImportResultDigest != importDigest ||
		authorization.VerificationRecipeDigest != wantRecipe ||
		authorization.EvidenceSnapshotDigest != evidenceDigest ||
		authorization.TrustProfileDigest != binding.profile.ProfileDigest ||
		authorization.InvocationID != task.verificationInvocationID() {
		return productionVerificationCheckpoint{}, false, fmt.Errorf("production verification checkpoint disagrees with task: %w",
			domain.ErrParentKeyMismatch)
	}
	if checkpoint.DiffStats != nil {
		if err := checkpoint.DiffStats.Validate(); err != nil ||
			checkpoint.DiffStats.BaseSHA != authorization.BaseSHA ||
			checkpoint.DiffStats.HeadSHA != authorization.HeadSHA {
			return productionVerificationCheckpoint{}, false, fmt.Errorf(
				"production verification checkpoint diff stats disagree with authorization: %w",
				domain.ErrParentKeyMismatch,
			)
		}
	}
	if checkpoint.ReviewGuide != nil && !reviewGuideMatchesImport(
		*checkpoint.ReviewGuide, checkpoint.Imported.Claims, authorization.HeadSHA,
	) {
		return productionVerificationCheckpoint{}, false, fmt.Errorf(
			"production verification checkpoint review guide disagrees with authorization: %w",
			domain.ErrParentKeyMismatch,
		)
	}
	if notice := checkpoint.Imported.ReviewGuideNotice; notice != nil &&
		(notice.Validate() != nil || (notice.Omission != nil) == (checkpoint.ReviewGuide != nil)) {
		return productionVerificationCheckpoint{}, false, fmt.Errorf(
			"production verification checkpoint review guide notice disagrees with its guide: %w",
			domain.ErrParentKeyMismatch,
		)
	}
	for _, artifact := range checkpoint.Artifacts {
		if err := verifyArtifactBlob(w.artifacts, artifact); err != nil {
			return productionVerificationCheckpoint{}, false, fmt.Errorf(
				"verify durable production checkpoint artifact: %w",
				retryableOrTerminal(ctx, err, domain.ErrParentKeyMismatch),
			)
		}
	}
	var stored domain.CandidateAuthorization
	if err := w.store.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		stored, err = tx.GetCandidateAuthorization(ctx, authorization.ID)
		return err
	}); err != nil {
		return productionVerificationCheckpoint{}, false, err
	}
	if !reflect.DeepEqual(stored, authorization) {
		return productionVerificationCheckpoint{}, false, fmt.Errorf("stored production authorization disagrees with checkpoint: %w",
			domain.ErrParentKeyMismatch)
	}
	return checkpoint, true, nil
}
