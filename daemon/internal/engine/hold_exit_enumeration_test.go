package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var pauseClassifiers = map[string]bool{
	"MutableAdmissionPolicyRefusal": true,
	"dispatchHoldReason":            true,
	"invocationDispatchHold":        true,
	"operatingGateHold":             true,
	"unattendedDispatchRefusal":     true,
	"workflowAdvancementFenced":     true,
}

var pauseSentinels = map[string]bool{
	"errShadowReviewBlocksReady":           true,
	"store.ErrTaskCancellationFenced":      true,
	"domain.ErrUnattendedOperationStopped": true,
	"domain.ErrBlockingSystemHealth":       true,
}

var holdRecorders = map[string]bool{
	"observeRunHold":                   true,
	"observeRefusalHold":               true,
	"recordRunHold":                    true,
	"holdBlockedTask":                  true,
	"recordPublicationEnvironmentHold": true,
	"recordRetryableHold":              true,
}

var holdlessPauseExits = map[string]string{
	"alternate_agent_retry.go:Engine.reconcileAlternateAgentRetries":    cancellationInProgress,
	"capability_retry.go:Engine.reconcileCapabilityRetries":             cancellationInProgress,
	"external_review_reentry.go:planExternalReviewReentry":              cancellationInProgress,
	"failure_retry.go:Engine.reconcileFailureRetries":                   cancellationInProgress,
	"check_failure_reentry.go:planCheckFailureReentry":                  cancellationInProgress,
	"hand_back_reentry.go:planHandBackReentry":                          cancellationInProgress,
	"operator_feedback.go:Engine.enqueueSpecificationAnswer":            cancellationInProgress,
	"operator_feedback.go:Engine.persistImplementationFeedback":         cancellationInProgress,
	"operator_feedback_retry.go:Engine.enqueueOperatorFeedbackRetry":    cancellationInProgress,
	"production_export_record.go:RecordProductionExecutionExport":       cancellationInProgress,
	"publication_continuation.go:Engine.enqueuePublicationContinuation": cancellationInProgress,
	"readiness_reentry.go:StartReadinessReentry":                        cancellationInProgress,
	"specification.go:Engine.enqueueSpecRevision":                       cancellationInProgress,
	"specification.go:Engine.startApprovedImplementation":               cancellationInProgress,
	"specification_discussion.go:Engine.enqueueSpecDiscussion":          cancellationInProgress,
	"task_execution.go:Engine.ResumeTaskInvocation":                     cancellationInProgress,
	"task_execution.go:Engine.RecoverTaskInvocation":                    cancellationInProgress,
	"task_execution.go:Engine.launchTaskInvocation":                     cancellationInProgress,
	"task_namer.go:Engine.nameTaskIfUnnamed":                            cancellationInProgress,

	"finding_adjudication.go:productionPublicationWorkflow.reconcileFindingAdjudicationWithDissent": cancellationInProgress,
	"finding_adjudication.go:productionPublicationWorkflow.reviseFindingAdjudication":               cancellationInProgress,
	"finding_adjudication.go:productionPublicationWorkflow.revisedFindingAdjudicationEntries":       cancellationInProgress,

	"attention_discussion.go:Engine.attentionDiscussionHeld": "gates a conversation reply, which has no run to hold",

	"held_work_notice.go:heldWorkTaskStopped": "reads the fence for the held-work notice; pauses no run",

	"production_publication.go:productionPublicationWorkflow.reconcileTask":         shadowReviewItemWait,
	"production_publication.go:productionPublicationWorkflow.completePublishedTask": shadowReviewItemWait,
}

const (
	cancellationInProgress = "task cancellation or durable workflow closure owns the stopped advancement"
	shadowReviewItemWait   = "shadow review waits on its open attention item; no reason code fits"
)

var unclassifiedPauseExits = map[string]string{
	"production_publication_holds.go:productionPublicationWorkflow.recordPublicationEnvironmentHold": "a cancelled " +
		"context is the daemon shutting down, not a cause an operator can act on",
	"production_review_gate.go:productionPublicationWorkflow.reconcileReviewGate": "the review gate's " +
		"pending round shows its own review state; no reason code fits",
	"finding_adjudication.go:productionPublicationWorkflow.reconcileFindingAdjudication": "finding " +
		"adjudication waits on its open attention item; no reason code fits",
	"production_workflow.go:Engine.quarantinePendingProductionMarker": "a quarantined marker " +
		"raises its own quarantine attention item; no reason code fits",
	"specification.go:Engine.specificationUnconfigured": "an engine without the " +
		"specification workflow raises its own notice; no reason code fits",
}

func TestEveryPauseExitRecordsAHold(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var found []string
	matched := map[string]bool{}
	unclassifiedSeen := map[string]bool{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || pauseClassifiers[fn.Name.Name] {
				continue
			}
			site := name + ":" + funcKey(fn)
			if _, listed := unclassifiedPauseExits[site]; listed {
				unclassifiedSeen[site] = true
				if usesPauseClassifier(fn) {
					t.Errorf("unclassifiedPauseExits lists %s, but it now uses a pause classifier; "+
						"move it to holdlessPauseExits or record its hold", site)
				}
				continue
			}
			if !usesPauseClassifier(fn) {
				continue
			}
			if _, listed := holdlessPauseExits[site]; listed {
				matched[site] = true
				continue
			}
			if !callsAny(fn, holdRecorders) {
				found = append(found, site)
			}
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Errorf("these functions pause a run on a classified cause without recording a hold:\n\t%s\n"+
			"Record the hold through one of the hold recorders, or list the function in "+
			"holdlessPauseExits with the reason it records none.",
			strings.Join(found, "\n\t"))
	}
	for site, reason := range holdlessPauseExits {
		if !matched[site] {
			t.Errorf("holdlessPauseExits lists %s (%s), but it no longer uses a pause classifier", site, reason)
		}
	}
	for site, reason := range unclassifiedPauseExits {
		if !unclassifiedSeen[site] {
			t.Errorf("unclassifiedPauseExits lists %s (%s), but no such function exists", site, reason)
		}
	}
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func usesPauseClassifier(fn *ast.FuncDecl) bool {
	var hit bool
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if hit {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := calleeName(call)
		if pauseClassifiers[name] {
			hit = true
			return false
		}
		if name == "Is" && isSelector(call.Fun, "errors") && len(call.Args) == 2 &&
			pauseSentinels[exprString(call.Args[1])] {
			hit = true
			return false
		}
		return true
	})
	return hit
}

func callsAny(fn *ast.FuncDecl, names map[string]bool) bool {
	var hit bool
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if hit {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && names[calleeName(call)] {
			hit = true
			return false
		}
		return true
	})
	return hit
}

func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

func isSelector(expr ast.Expr, pkg string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && ident.Name == pkg
}

func exprString(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if ident, ok := e.X.(*ast.Ident); ok {
			return ident.Name + "." + e.Sel.Name
		}
	}
	return ""
}
