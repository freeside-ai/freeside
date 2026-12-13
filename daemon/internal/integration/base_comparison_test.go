package integration_test

import (
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/engine"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

var oneCheckRecipe = []byte(`{"commands":[["/usr/bin/true"]],"capture":"none"}`)

type baseResult struct {
	exit   int
	refuse error
	text   string
}

var baseResults = map[string]baseResult{
	"the base passes":            {text: "The failed command passes on the base."},
	"the base fails":             {exit: 5, text: "It exited 5. The cause may be the host or the default branch; Freeside can't tell which."},
	"the base check can't start": {refuse: errors.New("no desktop session"), text: "no desktop session"},
}

func (p *checkPort) failWith(base baseResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exitCode, p.baseExit, p.baseRefuse = 1, base.exit, base.refuse
}

func (p *productionPublicationHarness) assertBaseComparison(
	t *testing.T, card domain.AttentionItem, want baseResult, baseSHA string,
) {
	t.Helper()
	if len(card.EvidenceSnapshot) < 2 {
		t.Fatalf("card evidence = %#v, want the verification's and the comparison", card.EvidenceSnapshot)
	}
	reader, err := p.blobs.Open(card.EvidenceSnapshot[len(card.EvidenceSnapshot)-1].Digest)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	if err := errors.Join(err, reader.Close()); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		want.text, "/usr/bin/true", "base commit " + baseSHA,
		"host " + string(domain.DaemonHostID), string(domain.BackendCordonedHostProcess), "still blocks publication",
	} {
		if !strings.Contains(string(raw), part) {
			t.Errorf("comparison lacks %q:\n%s", part, raw)
		}
	}
	for _, check := range p.checks.baseChecks {
		if check.BaseSHA != baseSHA {
			t.Errorf("base check ran on %s, want %s", check.BaseSHA, baseSHA)
		}
	}
	if len(p.checks.baseChecks) != 1 {
		t.Errorf("ran %d base checks, want one", len(p.checks.baseChecks))
	}
}

func (p *productionPublicationHarness) blockedCardAfterARestart(t *testing.T) domain.AttentionItem {
	t.Helper()
	id := domain.ProductionBlockedItemID(p.runID)
	stored := p.attentionItem(t, id)
	p.workflow = p.newEngine(t, productionCrashSeams{}, true)
	for range 2 {
		if _, err := p.reconcileLanes(); err != nil {
			t.Fatal(err)
		}
	}
	if rebuilt := p.attentionItem(t, id); !reflect.DeepEqual(rebuilt, stored) {
		t.Fatalf("card after the restart = %#v, want %#v", rebuilt, stored)
	}
	return stored
}

func TestABaseComparisonNeverReachesThePublicationGate(t *testing.T) {
	t.Parallel()
	lost := errors.New("process lost")
	type gate struct {
		checkpoint string
		evidence   []domain.Digest
	}
	gates := make(chan gate, len(baseResults))
	t.Run("outcomes", func(t *testing.T) {
		for name, base := range baseResults {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				p, port := newNoImageHarness(t, oneCheckRecipe)
				port.failWith(base)
				p.startAndRecordExport(t)
				p.workflow = p.newEngine(t, productionCrashSeams{afterBlocked: func() error { return lost }}, true)
				if result, err := p.reconcileLanes(); !errors.Is(err, lost) {
					t.Fatalf("the crash seam did not interrupt the card: %#v, %v", result, err)
				}
				card := p.blockedCardAfterARestart(t)
				p.assertBaseComparison(t, card, base, p.baseSHA)
				if refs, prs := p.forge.Counts(); refs != 0 || prs != 0 {
					t.Fatalf("a failed candidate reached the forge: %d refs, %d prs", refs, prs)
				}
				var got gate
				if err := p.store.Read(p.ctx, func(tx *store.ReadTx) error {
					entry, err := tx.GetInbox(p.ctx, "production-verification/"+string(p.runID)+"/"+p.replay.HeadSHA)
					got.checkpoint = string(entry.Payload)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				for _, artifact := range card.EvidenceSnapshot[:len(card.EvidenceSnapshot)-1] {
					got.evidence = append(got.evidence, artifact.Digest)
				}
				if strings.Contains(got.checkpoint, string(card.EvidenceSnapshot[len(card.EvidenceSnapshot)-1].Digest)) ||
					!strings.Contains(got.checkpoint, `"authorizes_publication":false`) {
					t.Fatalf("checkpoint names the comparison or authorizes the candidate: %s", got.checkpoint)
				}
				gates <- got
			})
		}
	})
	close(gates)
	first, ok := <-gates
	for next := range gates {
		if next.checkpoint != first.checkpoint || !slices.Equal(next.evidence, first.evidence) {
			t.Errorf("the base's result changed the checkpoint or its evidence:\n%+v\n%+v", first, next)
		}
	}
	if !ok {
		t.Fatal("no outcome reached its card")
	}
}

func TestReadinessReentryStopCardCarriesTheBaseComparison(t *testing.T) {
	t.Parallel()
	p, port := newNoImageHarness(t, oneCheckRecipe)
	p.publishReady(t)
	pushed := p.pushToPullRequest(t, "FOLLOWUP.md", "pushed after readiness\n")
	if _, started := p.invalidateReady(t, domain.ReadinessInvalidation{
		Reason: domain.ReadinessInvalidationHeadChanged, Bound: p.replay.HeadSHA, Observed: pushed,
	}); !started {
		t.Fatal("a head change started no re-entry")
	}
	base := baseResults["the base fails"]
	port.failWith(base)
	if result, err := p.reconcileLanes(); err != nil || result.BlockedItemsCreated != 1 {
		t.Fatalf("failed re-entry = %#v, %v", result, err)
	}
	p.assertBaseComparison(t, p.reentryStopItem(t), base, p.baseSHA)
}

func (p *productionPublicationHarness) failHandoffCheck(t *testing.T, port *checkPort, base baseResult) {
	t.Helper()
	p.workflow = p.newEngine(t, productionCrashSeams{
		afterVerification: func() error {
			port.failWith(base)
			return nil
		},
	}, true)
}

func TestHandoffFailureTheTipAloneReproducesBlocksAndRecovers(t *testing.T) {
	t.Parallel()
	lost := errors.New("process lost")
	for _, crash := range []string{"after the comparison row", "after the item"} {
		t.Run(crash, func(t *testing.T) {
			t.Parallel()
			p, port := newNoImageHarness(t, oneCheckRecipe)
			p.startAndRecordExport(t)
			tip, _ := p.advanceBaseBeforePublication(t, "UPSTREAM.md", "upstream change\n")
			base := baseResults["the base fails"]
			seams := productionCrashSeams{afterVerification: func() error {
				port.failWith(base)
				return nil
			}}
			if crash == "after the item" {
				seams.afterBlocked = func() error { return lost }
			} else {
				seams.transitionHook = func(transition engine.DurableTransition, side engine.DurableTransitionSide) error {
					if transition == engine.DurableTransitionVerificationEvidence &&
						side == engine.DurableTransitionAfter && len(port.baseChecks) == 1 {
						return lost
					}
					return nil
				}
			}
			p.workflow = p.newEngine(t, seams, true)
			var err error
			for pass := 0; pass < 3 && err == nil; pass++ {
				_, err = p.reconcileLanes()
			}
			if !errors.Is(err, lost) {
				t.Fatalf("the crash seam did not interrupt the handoff block: %v", err)
			}
			p.workflow = p.newEngine(t, productionCrashSeams{}, true)
			for range 2 {
				if _, err := p.reconcileLanes(); err != nil {
					t.Fatal(err)
				}
			}
			p.assertHandoffBlocked(t, domain.PublicationBlockHandoffVerification)
			card := p.attentionItem(t, domain.ProductionBlockedItemID(p.runID))
			p.assertBaseComparison(t, card, base, tip)
			if card.ItemVersion != 1 {
				t.Fatalf("recovered card version = %d, want 1", card.ItemVersion)
			}
		})
	}
}

func TestHandoffFailureTheTipDoesNotReproduceStillRemediates(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"the base passes", "the base check can't start"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, port := newNoImageHarness(t, oneCheckRecipe)
			p.startAndRecordExport(t)
			tip, _ := p.advanceBaseBeforePublication(t, "UPSTREAM.md", "upstream change\n")
			p.failHandoffCheck(t, port, baseResults[name])
			r := p.startHandoffConflictRemediation(t, 1)
			if r.authority.HandoffConflictCause != domain.HandoffConflictMergeVerificationFailed ||
				r.authority.Reentry.BaseSHA != tip || len(port.baseChecks) != 1 {
				t.Fatalf("authority = %#v after %d base checks, want a remediation at %s", r.authority, len(port.baseChecks), tip)
			}
			if strings.Contains(string(*r.input.HandoffConflict), "on the base") {
				t.Fatalf("the remediator's input carries the comparison: %s", *r.input.HandoffConflict)
			}
		})
	}
}
