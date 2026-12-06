package store

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/domain/domaintest"
)

func subsetDisputeFixture(t *testing.T, withPrior bool) (externalCycleFixture, domain.AttentionItem, domain.FindingAdjudication) {
	t.Helper()
	f := seedExternalCycle(t)
	prior := f.adjudication(t, externalCycleRound, map[domain.FindingID]domain.AdjudicationRoute{
		f.internal.ID: domain.RouteDecline, f.finding.ID: domain.RouteDecline,
	})
	if withPrior {
		if err := f.putAdjudication(t, prior); err != nil {
			t.Fatal(err)
		}
	}
	var item domain.AttentionItem
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
		record, err := tx.reviewRecordForRound(t.Context(), f.run.ID, externalCycleRound)
		if err != nil {
			return err
		}
		policy, err := tx.GetResolvedPolicy(t.Context(), f.run.ID)
		if err != nil {
			return err
		}
		binding := &domain.ReviewDisputeBinding{
			RunID: f.run.ID, Round: externalCycleRound,
			FindingIDs: []domain.FindingID{f.internal.ID, f.finding.ID}, CompletionEvidence: record.CompletionEvidence,
		}
		binding.Findings = []domain.DisputedFinding{{
			FindingID: f.internal.ID, Message: f.internal.Message,
			Location: f.internal.Location, Severity: f.internal.Severity,
			OfferedRoutes: domain.ReviewDisputeRoutes(f.internal, domain.CanonicalDeclaredPaths(policy), false),
		}}
		item, err = domain.NewAttentionItem(domain.AttentionItemInput{
			ID:        domain.ProductionFindingAdjudicationItemID(f.run.ID, externalCycleRound, 1),
			ProjectID: f.run.ProjectID, Subject: f.item.Subject,
			Type: domain.AttentionReviewDispute, Priority: domain.PriorityNormal, Reason: "choose routes",
			RequestedDecision: []domain.Action{domain.ActionAdjudicateFindings, domain.ActionStop},
			PRHeadSHA:         record.HeadSHA, ItemVersion: 1, InterruptionClass: domain.InterruptionPlannedGate,
			Status: domain.StatusOpen, ReviewDispute: binding,
		}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f, item, prior
}

func fullDisputeRows(f externalCycleFixture, item domain.AttentionItem) domain.AttentionItem {
	item.ReviewDispute.Findings = append(item.ReviewDispute.Findings, domain.DisputedFinding{
		FindingID: f.finding.ID, Message: f.finding.Message, Location: f.finding.Location, Severity: f.finding.Severity,
		External:      &domain.DisputedFindingExternal{ReviewerLogin: f.finding.External.ReviewerLogin, ThreadID: f.finding.External.ThreadID},
		OfferedRoutes: []domain.AdjudicationRoute{domain.RouteDecline, domain.RouteDefer},
	})
	return item
}

func putSubsetDispute(t *testing.T, f externalCycleFixture, item *domain.AttentionItem) {
	t.Helper()
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error { return putTestAttentionItem(t.Context(), tx, item) }); err != nil {
		t.Fatal(err)
	}
}

func TestReviewDisputeSubsetAuthenticatesOmittedFindings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"valid", "no prior", "missing external entry", "round", "finding", "evidence", "head", "message", "routes"} {
		t.Run(name, func(t *testing.T) {
			f, item, _ := subsetDisputeFixture(t, name != "no prior")
			switch name {
			case "missing external entry":
				item.ReviewDispute.FindingIDs = append(item.ReviewDispute.FindingIDs, f.second.ID)
			case "round":
				item.ReviewDispute.Round++
			case "finding":
				item.ReviewDispute.FindingIDs[1] = "invented"
			case "evidence":
				item.ReviewDispute.CompletionEvidence = "sha256:wrong"
			case "head":
				item.PRHeadSHA = "wrong"
			case "message":
				item.ReviewDispute.Findings[0].Message = "forged"
			case "routes":
				item.ReviewDispute.Findings[0].OfferedRoutes = []domain.AdjudicationRoute{domain.RouteRemediate}
			}
			err := f.st.Write(t.Context(), func(tx *WriteTx) error { return tx.PutAttentionItem(t.Context(), item) })
			if name == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("forged subset accepted")
			}
			if (name == "no prior" || name == "missing external entry") && !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("wrong error: %v", err)
			}
		})
	}
}

func decideSubsetDispute(t *testing.T, f externalCycleFixture, item domain.AttentionItem, message string) domain.AdjudicationDecision {
	t.Helper()
	command, err := domain.NewCommand(domain.CommandInput{
		CommandID: "subset-answer", DeviceID: "device-test", ItemID: item.ID, ItemVersion: item.ItemVersion,
		PRHeadSHA: item.PRHeadSHA, ArtifactDigests: item.ArtifactDigests,
		Action: domain.ActionAdjudicateFindings, Message: message,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
		if err := tx.PutCommand(t.Context(), command); err != nil {
			return err
		}
		item.Status = domain.StatusResolved
		item.ItemVersion++
		item, err = item.WithDecidedAt(reentryAt.Add(2 * time.Hour))
		if err != nil {
			return err
		}
		return tx.PutAttentionItem(t.Context(), domaintest.MustConclude(item))
	}); err != nil {
		t.Fatal(err)
	}
	return domain.AdjudicationDecision{CommandID: command.CommandID, ItemID: item.ID, ItemVersion: command.ItemVersion}
}

func TestReviewDisputeSubsetHumanAnswerPreservesPriorAndReadsBack(t *testing.T) {
	t.Parallel()
	// "valid" is a command stored before reasons existed. The reason cases
	// hold the entry to the command's reason: the gate re-derives it.
	for _, name := range []string{"valid", "with reason", "changed reason", "dropped reason", "missing choice", "omitted choice", "changed omitted", "dropped omitted"} {
		t.Run(name, func(t *testing.T) {
			f, item, prior := subsetDisputeFixture(t, true)
			putSubsetDispute(t, f, &item)
			message := `[{"finding_id":"` + string(f.internal.ID) + `","route":"defer"}]`
			entryReason := ""
			switch name {
			case "with reason", "changed reason", "dropped reason":
				message = `[{"finding_id":"` + string(f.internal.ID) + `","route":"defer","reason":"Tracked separately."}]`
				entryReason = map[string]string{"with reason": "Tracked separately.", "changed reason": "Something else."}[name]
			}
			if name == "missing choice" {
				message = `[]`
			}
			if name == "omitted choice" {
				message = `[{"finding_id":"` + string(f.finding.ID) + `","route":"defer"}]`
			}
			decision := decideSubsetDispute(t, f, item, message)
			entries := slices.Clone(prior.Entries)
			for index, entry := range entries {
				if entry.FindingID == f.internal.ID || name == "changed omitted" {
					var err error
					entries[index], err = domain.NewHumanAdjudicationEntry(entry.FindingID, domain.RouteDefer, entryReason)
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			if name == "dropped omitted" {
				entries = slices.DeleteFunc(entries, func(e domain.FindingAdjudicationEntry) bool { return e.FindingID == f.finding.ID })
			}
			human, err := domain.NewHumanSuccessorFindingAdjudication(prior, entries, decision, reentryAt.Add(2*time.Hour))
			if name == "dropped omitted" {
				if err == nil {
					t.Fatal("changed batch accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			err = f.putAdjudication(t, human)
			if name != "valid" && name != "with reason" {
				if !errors.Is(err, domain.ErrParentKeyMismatch) {
					t.Fatalf("invalid answer: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
				if _, err := tx.GetAttentionItem(t.Context(), item.ID); err != nil {
					return err
				}
				if _, err := tx.GetAttentionItemRecord(t.Context(), item.ID); err != nil {
					return err
				}
				got, err := tx.GetFindingAdjudicationForRound(t.Context(), f.run.ID, externalCycleRound)
				if err == nil && !reflect.DeepEqual(got, human) {
					t.Fatal("human round trip differs")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReviewDisputeSubsetRefusesHumanFirstRevisionWithoutRecursion(t *testing.T) {
	t.Parallel()
	f, item, _ := subsetDisputeFixture(t, false)
	item = fullDisputeRows(f, item)
	putSubsetDispute(t, f, &item)
	ids := slices.Clone(item.ReviewDispute.FindingIDs)
	slices.Sort(ids)
	choices := make([]struct {
		FindingID domain.FindingID         `json:"finding_id"`
		Route     domain.AdjudicationRoute `json:"route"`
	}, 0, len(ids))
	var entries []domain.FindingAdjudicationEntry
	for _, id := range ids {
		entry, err := domain.NewHumanAdjudicationEntry(id, domain.RouteDecline, "")
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, entry)
		choices = append(choices, struct {
			FindingID domain.FindingID         `json:"finding_id"`
			Route     domain.AdjudicationRoute `json:"route"`
		}{id, domain.RouteDecline})
	}
	body, err := json.Marshal(choices)
	if err != nil {
		t.Fatal(err)
	}
	decision := decideSubsetDispute(t, f, item, string(body))
	human, err := domain.NewHumanFindingAdjudication(f.run.ID, externalCycleRound, f.run.SpecDigest,
		f.adjudication(t, externalCycleRound, map[domain.FindingID]domain.AdjudicationRoute{f.internal.ID: domain.RouteDecline}).InstructionSnapshotDigest,
		f.run.PolicyDigest, entries, decision, reentryAt.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.putAdjudication(t, human); err != nil {
		t.Fatal(err)
	}
	item.ReviewDispute.Findings = item.ReviewDispute.Findings[:1]
	err = f.st.Read(t.Context(), func(tx *ReadTx) error { return tx.gateExecutableReviewDispute(t.Context(), item) })
	if !errors.Is(err, domain.ErrParentKeyMismatch) {
		t.Fatalf("human first revision: %v", err)
	}
}

func TestReviewDisputeDisplayedSetRefusesTampering(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"delete row", "add row", "substitute row", "missing record", "corrupt record"} {
		t.Run(name, func(t *testing.T) {
			f, item, _ := subsetDisputeFixture(t, true)
			if name == "delete row" {
				item = fullDisputeRows(f, item)
			}
			putSubsetDispute(t, f, &item)
			var original domain.AttentionItem
			if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
				var err error
				original, err = tx.GetAttentionItem(t.Context(), item.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			item = original
			if name == "delete row" {
				item.ReviewDispute.Findings = item.ReviewDispute.Findings[:1]
			}
			if name == "add row" || name == "substitute row" {
				item = fullDisputeRows(f, item)
			}
			if name == "substitute row" {
				item.ReviewDispute.Findings = item.ReviewDispute.Findings[1:]
			}
			if name != "missing record" && name != "corrupt record" {
				item.ItemVersion++
				err := f.st.Write(t.Context(), func(tx *WriteTx) error { return tx.PutAttentionItem(t.Context(), item) })
				if !errors.Is(err, ErrImmutableConflict) {
					t.Fatalf("changed set write: %v", err)
				}
				item.ItemVersion--
			}
			if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
				if name == "missing record" {
					_, err := tx.tx.ExecContext(t.Context(), `DELETE FROM review_dispute_rows WHERE item_id = ?`, item.ID)
					return err
				}
				if name == "corrupt record" {
					_, err := tx.tx.ExecContext(t.Context(), `UPDATE review_dispute_rows SET finding_ids = 'invalid' WHERE item_id = ?`, item.ID)
					return err
				}
				body, err := json.Marshal(item)
				if err != nil {
					return err
				}
				_, err = tx.tx.ExecContext(t.Context(), `UPDATE attention_items SET body = ? WHERE id = ?`, string(body), item.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, history := range []bool{false, true} {
				err := f.st.Read(t.Context(), func(tx *ReadTx) error {
					if history {
						_, err := tx.GetAttentionItemRecord(t.Context(), item.ID)
						return err
					}
					_, err := tx.GetAttentionItem(t.Context(), item.ID)
					return err
				})
				if !errors.Is(err, errRowInconsistent) {
					t.Fatalf("history=%v: %v", history, err)
				}
			}
			err := f.st.Write(t.Context(), func(tx *WriteTx) error { return tx.PutAttentionItem(t.Context(), item) })
			if !errors.Is(err, errRowInconsistent) {
				t.Fatalf("tampered replay: %v", err)
			}
		})
	}
}

func TestReviewDisputeFirstRoutedTransitionRecordsSet(t *testing.T) {
	t.Parallel()
	f, routed, _ := subsetDisputeFixture(t, true)
	// A legacy card without a binding can gain its first routed binding.
	legacy := routed
	legacy.ReviewDispute = nil
	legacy.RequestedDecision = []domain.Action{domain.ActionStop}
	putSubsetDispute(t, f, &legacy)
	routed.ItemVersion++
	putSubsetDispute(t, f, &routed)
	// Both a replay and a later delivery update must retain the same record.
	putSubsetDispute(t, f, &routed)
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error { _, err := tx.GetAttentionItem(t.Context(), routed.ID); return err }); err != nil {
		t.Fatal(err)
	}
}

// settledDisputeFixture is a card raised by the per-finding path: the
// internal finding's confident decline is settled, and the unrated external
// finding's decline waits for a person.
func settledDisputeFixture(t *testing.T, withPrior bool) (externalCycleFixture, domain.AttentionItem, domain.FindingAdjudication) {
	t.Helper()
	f, item, prior := subsetDisputeFixture(t, withPrior)
	item = fullDisputeRows(f, item)
	decline := domain.RouteDecline
	item.ReviewDispute.Findings[0].SettledRoute = &decline
	return f, item, prior
}

// TestReviewDisputeSettledRouteIsRederived is the tamper test for #3436: a
// settled route lets a row go unanswered, so the gate re-derives it from the
// round's latest model-authored adjudication on write and on read. A row with
// none must be answered and grants nothing, so it passes as a fallback card's
// row or one stored before the field existed.
func TestReviewDisputeSettledRouteIsRederived(t *testing.T) {
	t.Parallel()
	defer_ := domain.RouteDefer
	decline := domain.RouteDecline
	for name, tc := range map[string]struct {
		mutate    func(*domain.ReviewDisputeBinding)
		withPrior bool
		accepted  bool
	}{
		"settled":          {func(*domain.ReviewDisputeBinding) {}, true, true},
		"legacy unsettled": {func(b *domain.ReviewDisputeBinding) { b.Findings[0].SettledRoute = nil }, true, true},
		"other route":      {func(b *domain.ReviewDisputeBinding) { b.Findings[0].SettledRoute = &defer_ }, true, false},
		"no adjudication":  {func(*domain.ReviewDisputeBinding) {}, false, false},
		"held finding settled": {func(b *domain.ReviewDisputeBinding) {
			b.Findings[0].SettledRoute, b.Findings[1].SettledRoute = nil, &decline
		}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, item, _ := settledDisputeFixture(t, tc.withPrior)
			tc.mutate(item.ReviewDispute)
			err := f.st.Write(t.Context(), func(tx *WriteTx) error { return putTestAttentionItem(t.Context(), tx, &item) })
			if tc.accepted != (err == nil) || (err != nil && !errors.Is(err, domain.ErrParentKeyMismatch)) {
				t.Fatalf("write: %v, want accepted %t", err, tc.accepted)
			}
		})
	}
	t.Run("forged on read", func(t *testing.T) {
		f, item, _ := settledDisputeFixture(t, true)
		putSubsetDispute(t, f, &item)
		item.ReviewDispute.Findings[0].SettledRoute, item.ReviewDispute.Findings[1].SettledRoute = nil, &decline
		if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
			body, err := json.Marshal(item)
			if err != nil {
				return err
			}
			_, err = tx.tx.ExecContext(t.Context(), `UPDATE attention_items SET body = ? WHERE id = ?`, string(body), item.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
			_, err := tx.GetAttentionItem(t.Context(), item.ID)
			return err
		}); !errors.Is(err, domain.ErrParentKeyMismatch) {
			t.Fatalf("forged settled route read: %v", err)
		}
	})
}

// TestReviewDisputeSettledRowKeepsItsRoute: an answer that leaves a settled
// row out keeps the predecessor's entry, which must hold the route the card
// showed, and a row with no settled route can't be left out.
func TestReviewDisputeSettledRowKeepsItsRoute(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"kept", "overridden", "unsettled omitted", "kept entry changed"} {
		t.Run(name, func(t *testing.T) {
			f, item, prior := settledDisputeFixture(t, true)
			if name == "unsettled omitted" {
				item.ReviewDispute.Findings[0].SettledRoute = nil
			}
			putSubsetDispute(t, f, &item)
			external := `{"finding_id":"` + string(f.finding.ID) + `","route":"defer","reason":"Tracked separately."}`
			message := `[` + external + `]`
			if name == "overridden" {
				message = `[` + external + `,{"finding_id":"` + string(f.internal.ID) + `","route":"defer"}]`
				if f.finding.ID > f.internal.ID {
					message = `[{"finding_id":"` + string(f.internal.ID) + `","route":"defer"},` + external + `]`
				}
			}
			decision := decideSubsetDispute(t, f, item, message)
			entries := slices.Clone(prior.Entries)
			for index, entry := range entries {
				var err error
				switch {
				case entry.FindingID == f.finding.ID:
					entries[index], err = domain.NewHumanAdjudicationEntry(entry.FindingID, domain.RouteDefer, "Tracked separately.")
				case name == "overridden" || name == "kept entry changed":
					entries[index], err = domain.NewHumanAdjudicationEntry(entry.FindingID, domain.RouteDefer, "")
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			human, err := domain.NewHumanSuccessorFindingAdjudication(prior, entries, decision, reentryAt.Add(2*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			err = f.putAdjudication(t, human)
			if name == "kept" || name == "overridden" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrParentKeyMismatch) {
				t.Fatalf("invalid answer: %v", err)
			}
		})
	}
}

func TestReviewDisputeDecisionIgnoresDiscussAndLaterVersions(t *testing.T) {
	t.Parallel()
	f, item, _ := subsetDisputeFixture(t, true)
	item.RequestedDecision = append(item.RequestedDecision, domain.ActionDiscuss)
	putSubsetDispute(t, f, &item)
	discuss, err := domain.NewCommand(domain.CommandInput{
		CommandID: "subset-discuss", DeviceID: "device-test", ItemID: item.ID, ItemVersion: item.ItemVersion,
		PRHeadSHA: item.PRHeadSHA, ArtifactDigests: item.ArtifactDigests,
		Action: domain.ActionDiscuss, Message: "Why decline this?",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error { return tx.PutCommand(t.Context(), discuss) }); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
		_, terminal, err := tx.ReviewDisputeDecision(t.Context(), item.ID)
		if err == nil && terminal != nil {
			t.Fatalf("discuss concluded the dispute: %+v", terminal)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	decision := decideSubsetDispute(t, f, item, `[{"finding_id":"`+string(f.internal.ID)+`","route":"defer"}]`)
	if err := f.st.Write(t.Context(), func(tx *WriteTx) error {
		decided, err := tx.GetAttentionItem(t.Context(), item.ID)
		if err != nil {
			return err
		}
		decided.ItemVersion++
		return tx.PutAttentionItem(t.Context(), decided)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
		_, terminal, err := tx.ReviewDisputeDecision(t.Context(), item.ID)
		if err == nil && (terminal == nil || terminal.CommandID != decision.CommandID) {
			t.Fatalf("terminal after a later version advance = %+v", terminal)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReviewDisputeAdjudicationBlockIsRederived(t *testing.T) {
	t.Parallel()
	defer_ := domain.RouteDefer
	for name, tc := range map[string]struct {
		forge    func(*domain.DisputedFindingAdjudication)
		accepted bool
	}{
		"derived":          {func(*domain.DisputedFindingAdjudication) {}, true},
		"forged rationale": {func(b *domain.DisputedFindingAdjudication) { b.Rationale = "forged operator-facing rationale" }, false},
		"forged lean":      {func(b *domain.DisputedFindingAdjudication) { b.Lean = &defer_ }, false},
		"forged threshold": {func(b *domain.DisputedFindingAdjudication) { b.BelowThreshold = !b.BelowThreshold }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, item, prior := settledDisputeFixture(t, true)
			var derived *domain.DisputedFindingAdjudication
			if err := f.st.Read(t.Context(), func(tx *ReadTx) error {
				policy, err := tx.GetResolvedPolicy(t.Context(), item.ReviewDispute.RunID)
				if err != nil {
					return err
				}
				derived, err = domain.DisputedFindingAdjudicationIn(&prior, item.ReviewDispute.Findings[0].FindingID,
					domain.ResolvedDispatchThreshold(policy, domain.FindingConfidenceThresholdKey))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if derived == nil {
				t.Fatal("fixture's settled row has no derived adjudication block")
			}
			tc.forge(derived)
			item.ReviewDispute.Findings[0].Adjudication = derived
			err := f.st.Write(t.Context(), func(tx *WriteTx) error { return putTestAttentionItem(t.Context(), tx, &item) })
			if tc.accepted != (err == nil) || (err != nil && !errors.Is(err, domain.ErrParentKeyMismatch)) {
				t.Fatalf("write: %v, want accepted %t", err, tc.accepted)
			}
		})
	}
}
