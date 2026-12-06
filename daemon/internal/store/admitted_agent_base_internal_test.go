package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func testAdmittedAgentBase(
	t *testing.T, harness domain.HarnessClientKind, digest string, admittedAt time.Time,
) domain.AdmittedAgentBase {
	t.Helper()
	base, err := domain.NewAdmittedAgentBase(domain.AdmittedAgentBaseInput{
		Harness:      harness,
		ImageRef:     domain.ImageRef("127.0.0.1:5100/freeside-agent-claude@sha256:" + strings.Repeat(digest, 64)),
		HarnessBuild: "claude-code 2.1.319", SourceRepoID: 1278475858, SourceRepository: "freeside-ai/freeside",
		SourceCommit: strings.Repeat("1", 40), SourceTreeSHA: strings.Repeat("2", 40), AdmittedAt: admittedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return base
}

// A base records once: recording the same build again returns the first
// row. The pointer advances only to a recorded base of its own harness, and
// reads back with the base it names.
func TestAdmittedAgentBaseRecordsOnceAndPointsOnlyAtARecordedBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openProjectImageStore(t)
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	base := testAdmittedAgentBase(t, domain.HarnessClientClaudeCode, "a", at)
	codex := testAdmittedAgentBase(t, domain.HarnessClientCodexCLI, "b", at)
	pointer := domain.AdmittedAgentBasePointer{
		Harness: domain.HarnessClientClaudeCode, BaseID: base.ID, AdvancedAt: at,
	}
	advance := func(p domain.AdmittedAgentBasePointer) error {
		return st.WriteInternal(ctx, func(tx *InternalTx) error { return tx.AdvanceAdmittedAgentBasePointer(ctx, p) })
	}

	if err := advance(pointer); !errors.Is(err, ErrAdmittedAgentBaseUnrecorded) {
		t.Fatalf("advance to an unrecorded base = %v, want ErrAdmittedAgentBaseUnrecorded", err)
	}
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, err := tx.RecordAdmittedAgentBase(ctx, base); err != nil {
			return err
		}
		_, err := tx.RecordAdmittedAgentBase(ctx, codex)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	foreign := pointer
	foreign.BaseID = codex.ID
	if err := advance(foreign); !errors.Is(err, ErrAdmittedAgentBaseUnrecorded) {
		t.Fatalf("advance to another harness's base = %v, want ErrAdmittedAgentBaseUnrecorded", err)
	}

	again := testAdmittedAgentBase(t, domain.HarnessClientClaudeCode, "a", at.Add(time.Hour))
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		recorded, err := tx.RecordAdmittedAgentBase(ctx, again)
		if err == nil && recorded != base {
			t.Errorf("recording the same base again = %+v, want the first row %+v", recorded, base)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := advance(pointer); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		got, named, found, err := tx.GetAdmittedAgentBasePointer(ctx, domain.HarnessClientClaudeCode)
		if err != nil || !found || got != pointer || named != base {
			t.Errorf("pointer = %+v %+v %v err=%v, want %+v naming %+v", got, named, found, err, pointer, base)
		}
		if _, _, found, err := tx.GetAdmittedAgentBasePointer(ctx, domain.HarnessClientCodexCLI); err != nil || found {
			t.Errorf("codex pointer found=%v err=%v, want none", found, err)
		}
		byImage, found, err := tx.FindAdmittedAgentBaseByImage(ctx, base.ImageRef)
		if err != nil || !found || byImage != base {
			t.Errorf("find by image = %+v %v err=%v", byImage, found, err)
		}
		if _, found, err := tx.FindAdmittedAgentBaseByImage(ctx, domain.ImageRef(
			"ghcr.io/owner/base@sha256:"+strings.Repeat("c", 64))); err != nil || found {
			t.Errorf("find an operator's base found=%v err=%v, want none", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A source moved only outside what the build reads rebuilds the same
	// image, which records again from its own tree; the image finds the
	// latest record.
	moved, err := domain.NewAdmittedAgentBase(domain.AdmittedAgentBaseInput{
		Harness: base.Harness, ImageRef: base.ImageRef, HarnessBuild: base.HarnessBuild,
		SourceRepoID: base.SourceRepoID, SourceRepository: base.SourceRepository,
		SourceCommit: strings.Repeat("3", 40), SourceTreeSHA: strings.Repeat("4", 40), AdmittedAt: at.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordAdmittedAgentBase(ctx, moved)
		return err
	}); err != nil {
		t.Fatalf("record the same image from a moved tree: %v", err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		byImage, found, err := tx.FindAdmittedAgentBaseByImage(ctx, base.ImageRef)
		if err != nil || !found || byImage != moved {
			t.Errorf("find by a twice-admitted image = %+v %v err=%v, want %+v", byImage, found, err, moved)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdmittedAgentBaseRefsOnRegistry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openProjectImageStore(t)
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	recordBase := func(ref, commit, tree string, offset time.Duration) domain.ImageRef {
		t.Helper()
		base, err := domain.NewAdmittedAgentBase(domain.AdmittedAgentBaseInput{
			Harness: domain.HarnessClientClaudeCode, ImageRef: domain.ImageRef(ref),
			HarnessBuild: "claude-code 2.1.319", SourceRepoID: 1278475858,
			SourceRepository: "freeside-ai/freeside",
			SourceCommit:     strings.Repeat(commit, 40), SourceTreeSHA: strings.Repeat(tree, 40),
			AdmittedAt: at.Add(offset),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
			_, err := tx.RecordAdmittedAgentBase(ctx, base)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return base.ImageRef
	}
	port5216First := recordBase("127.0.0.1:5216/freeside-agent-claude@sha256:"+strings.Repeat("1", 64), "1", "a", 0)
	port521 := recordBase("127.0.0.1:521/freeside-agent-claude@sha256:"+strings.Repeat("2", 64), "2", "b", time.Minute)
	shared := recordBase("ghcr.io/acme/freeside-agent-claude@sha256:"+strings.Repeat("3", 64), "3", "c", 2*time.Minute)
	// Same image admitted again from a moved tree must appear once.
	recordBase(string(port5216First), "4", "d", 3*time.Minute)
	port5216Second := recordBase("127.0.0.1:5216/freeside-agent-claude@sha256:"+strings.Repeat("5", 64), "5", "e", 4*time.Minute)

	if err := st.Read(ctx, func(tx *ReadTx) error {
		got5216, err := tx.AdmittedAgentBaseRefsOnRegistry(ctx, "127.0.0.1:5216")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{port5216First, port5216Second}; !slices.Equal(got5216, want) {
			t.Errorf("5216 refs = %v, want %v", got5216, want)
		}
		got521, err := tx.AdmittedAgentBaseRefsOnRegistry(ctx, "127.0.0.1:521")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{port521}; !slices.Equal(got521, want) {
			t.Errorf("521 refs = %v, want %v", got521, want)
		}
		gotShared, err := tx.AdmittedAgentBaseRefsOnRegistry(ctx, "ghcr.io/acme")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{shared}; !slices.Equal(gotShared, want) {
			t.Errorf("shared refs = %v, want %v", gotShared, want)
		}
		if _, err := tx.AdmittedAgentBaseRefsOnRegistry(ctx, ""); err == nil {
			t.Error("empty registry was accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdmittedAgentBaseReadFailsWhenItsColumnsNoLongerAddressIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openProjectImageStore(t)
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	base := testAdmittedAgentBase(t, domain.HarnessClientClaudeCode, "a", at)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		if _, err := tx.RecordAdmittedAgentBase(ctx, base); err != nil {
			return err
		}
		return tx.AdvanceAdmittedAgentBasePointer(ctx, domain.AdmittedAgentBasePointer{
			Harness: domain.HarnessClientClaudeCode, BaseID: base.ID, AdvancedAt: at,
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE admitted_agent_bases SET source_commit = ? WHERE id = ?`, strings.Repeat("3", 40), base.ID,
	); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		if _, _, _, err := tx.GetAdmittedAgentBasePointer(ctx, domain.HarnessClientClaudeCode); !errors.Is(err, errRowInconsistent) {
			t.Errorf("pointer read over a re-addressed base = %v, want errRowInconsistent", err)
		}
		if _, _, err := tx.FindAdmittedAgentBaseByImage(ctx, base.ImageRef); !errors.Is(err, errRowInconsistent) {
			t.Errorf("find by image over a re-addressed base = %v, want errRowInconsistent", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAdmittedAgentBasePointerReadRefusesABaseOfAnotherHarness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openProjectImageStore(t)
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	codex := testAdmittedAgentBase(t, domain.HarnessClientCodexCLI, "b", at)
	if err := st.WriteInternal(ctx, func(tx *InternalTx) error {
		_, err := tx.RecordAdmittedAgentBase(ctx, codex)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO admitted_agent_base_pointers (harness, base_id, advanced_at) VALUES (?, ?, ?)`,
		string(domain.HarnessClientClaudeCode), codex.ID, formatTime(at),
	); err != nil {
		t.Fatal(err)
	}
	if err := st.Read(ctx, func(tx *ReadTx) error {
		if _, _, found, err := tx.GetAdmittedAgentBasePointer(ctx, domain.HarnessClientClaudeCode); !errors.Is(err, errRowInconsistent) || found {
			t.Errorf("pointer naming a codex base found=%v err=%v, want errRowInconsistent", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
