package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/signet"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func writeAttachment(t *testing.T, path string, body []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func attachmentSubmitConfig(t *testing.T, root, id string) submitCommandConfig {
	t.Helper()
	taskPath, policyPath, publicationPath := writeSubmissionInputs(t, root)
	return submitCommandConfig{
		SubmissionID: id,
		DBPath:       filepath.Join(root, "freeside.db"),
		TaskPath:     taskPath, PolicyPath: policyPath, WorkUnitPath: declaredWorkUnit(t), PublicationPath: publicationPath,
		ProjectID: "proj-submit",
	}
}

func TestSubmitCommandRefusesAnUnstoredAttachment(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root := t.TempDir()
	cfg := attachmentSubmitConfig(t, root, "unstored-attach")
	cfg.AttachPaths = []string{writeAttachment(t, filepath.Join(root, "notes.txt"), []byte("notes"))}
	seedTemplateStore(t, cfg.DBPath)
	if _, err := runSubmitCommand(ctx, cfg); err != nil {
		t.Fatalf("submit: %v", err)
	}
	for _, path := range []string{cfg.DBPath, cfg.DBPath + "-wal", cfg.DBPath + "-shm", cfg.DBPath + ".blobs"} {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	_, err := runSubmitCommand(ctx, submitCommandConfig{DBPath: cfg.DBPath, RetrySubmissionID: cfg.SubmissionID})
	if !errors.Is(err, signet.ErrAttachmentNotStored) {
		t.Fatalf("retry without the blob: error = %v, want ErrAttachmentNotStored", err)
	}
	st := storetest.Open(t, cfg.DBPath, store.Options{})
	defer func() { _ = st.Close() }()
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		if _, err := tx.GetManualSubmission(ctx, "cli:"+cfg.SubmissionID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("submission after refusal = %v, want none", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachFlag(t *testing.T) {
	t.Parallel()
	var paths attachFlag
	for _, value := range []string{"a.png", "dir/b.txt"} {
		if err := paths.Set(value); err != nil {
			t.Fatalf("Set(%q): %v", value, err)
		}
	}
	if want := (attachFlag{"a.png", "dir/b.txt"}); !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	if err := new(attachFlag).Set(""); err == nil {
		t.Fatal("Set accepted an empty path")
	}
}

func TestSubmitSavesNoJournalWhenAttachmentBytesCannotBeStored(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := attachmentSubmitConfig(t, root, "unstorable-attach")
	cfg.AttachPaths = []string{writeAttachment(t, filepath.Join(root, "notes.txt"), []byte("notes"))}
	if err := os.WriteFile(cfg.DBPath+".blobs", []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runSubmitCommand(t.Context(), cfg); err == nil || !strings.Contains(err.Error(), "store attachment bytes") {
		t.Fatalf("submit = %v, want the attachment store failure", err)
	}
	if _, err := os.Stat(submissionJournalPath(cfg.DBPath, cfg.SubmissionID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("journal after unstored attachment bytes: %v, want absent", err)
	}
}
