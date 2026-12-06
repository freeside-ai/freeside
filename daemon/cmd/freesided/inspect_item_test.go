package main

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
)

const seededQuestionRunID domain.RunID = "run-freeside-question"

var seededQuestionItemID = domain.ItemID("question-" + string(domain.SpecificationInvocationID(seededQuestionRunID, 1)))

func TestInspectItemGolden(t *testing.T) {
	t.Parallel()
	st, _ := openSeededStore(t)
	item, err := readAttentionItemFrom(t.Context(), st, seededQuestionItemID)
	if err != nil {
		t.Fatal(err)
	}
	if item.Error != nil || item.AgentQuestion == nil || len(item.AgentQuestion.Decisions) != 1 {
		t.Fatalf("item = %+v, want the seeded question", item)
	}
	got, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "inspect_item", append(got, '\n'))

	record := readRecord(t, st, taskOfRun(t, st, seededQuestionRunID))
	if recordItem(record, seededQuestionItemID) == nil {
		t.Fatalf("record does not list %s", seededQuestionItemID)
	}
	if out := mustJSON(t, record); bytes.Contains(out, []byte(item.AgentQuestion.Decisions[0].Question)) {
		t.Fatal("the task record carries the agent's question")
	}
}
