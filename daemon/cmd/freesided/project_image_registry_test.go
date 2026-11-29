package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/store/storetest"
)

func TestProjectImageRegistryReferences(t *testing.T) {
	t.Parallel()
	const registry = "127.0.0.1:5216"
	ctx := t.Context()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	seedDB := func(t *testing.T, populate func(*store.Store)) string {
		t.Helper()
		dbPath := filepath.Join(t.TempDir(), "freeside.db")
		st := storetest.Open(t, dbPath, store.Options{})
		populate(st)
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		return dbPath
	}

	t.Run("recorded project image on port keeps registry", func(t *testing.T) {
		t.Parallel()
		ref := domain.ImageRef(registry + "/project-a@sha256:" + strings.Repeat("1", 64))
		dbPath := seedDB(t, func(st *store.Store) {
			image, err := domain.NewProjectImage(domain.ProjectImageInput{
				Repository: "acme/widgets", RepositoryID: 42,
				CommitSHA:          strings.Repeat("a", 40),
				RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
				PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
				BaseImageRef:       domain.ImageRef("ghcr.io/acme/base@sha256:" + strings.Repeat("c", 64)),
				ImageRef:           ref,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return tx.RecordProjectImage(ctx, image)
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		if want := []string{"project_images: " + string(ref)}; !slices.Equal(refs, want) {
			t.Fatalf("refs = %v, want %v", refs, want)
		}
	})

	t.Run("admitted agent base on port keeps registry", func(t *testing.T) {
		t.Parallel()
		ref := domain.ImageRef(registry + "/freeside-agent-claude@sha256:" + strings.Repeat("2", 64))
		dbPath := seedDB(t, func(st *store.Store) {
			base, err := domain.NewAdmittedAgentBase(domain.AdmittedAgentBaseInput{
				Harness: domain.HarnessClientClaudeCode, ImageRef: ref,
				HarnessBuild: "claude-code 2.1.319", SourceRepoID: 42,
				SourceRepository: "acme/freeside",
				SourceCommit:     strings.Repeat("1", 40), SourceTreeSHA: strings.Repeat("2", 40),
				AdmittedAt: at,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				_, err := tx.RecordAdmittedAgentBase(ctx, base)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		if want := []string{"admitted_agent_bases: " + string(ref)}; !slices.Equal(refs, want) {
			t.Fatalf("refs = %v, want %v", refs, want)
		}
	})

	t.Run("instance images settings keep registry on incomplete record", func(t *testing.T) {
		t.Parallel()
		exporterRef := domain.ImageRef(registry + "/exporter@sha256:" + strings.Repeat("5", 64))
		reviewRef := domain.ImageRef(registry + "/review@sha256:" + strings.Repeat("3", 64))
		baseRef := domain.ImageRef(registry + "/agent-claude@sha256:" + strings.Repeat("4", 64))
		dbPath := seedDB(t, func(st *store.Store) {
			raw, err := json.Marshal(domain.InstanceImageSettings{
				Exporter:  exporterRef,
				Review:    reviewRef,
				AgentBase: &baseRef,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
					Section: domain.InstanceSectionImages, Value: raw, SetBy: "cli:operator",
				}, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		want := []string{
			"instance setting images.exporter: " + string(exporterRef),
			"instance setting images.review: " + string(reviewRef),
			"instance setting images.agent_base: " + string(baseRef),
		}
		if !slices.Equal(refs, want) {
			t.Fatalf("refs = %v, want %v", refs, want)
		}
	})

	t.Run("project agent_image setting keeps registry even when project is disabled and incomplete", func(t *testing.T) {
		t.Parallel()
		agentRef := domain.ImageRef(registry + "/agent@sha256:" + strings.Repeat("6", 64))
		dbPath := seedDB(t, func(st *store.Store) {
			raw, err := json.Marshal(agentRef)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
					ProjectID: "project-disabled", Section: domain.ProjectSectionAgentImage,
					Value: raw, SetBy: "cli:operator",
				}, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		want := []string{`project "project-disabled" setting agent_image: ` + string(agentRef)}
		if !slices.Equal(refs, want) {
			t.Fatalf("refs = %v, want %v", refs, want)
		}
	})

	t.Run("loopback alias settings keep registry", func(t *testing.T) {
		t.Parallel()
		localhostRef := domain.ImageRef("localhost:5216/exporter@sha256:" + strings.Repeat("5", 64))
		ipv6Ref := domain.ImageRef("[::1]:5216/review@sha256:" + strings.Repeat("3", 64))
		loopbackNetRef := domain.ImageRef("127.0.0.2:5216/agent-claude@sha256:" + strings.Repeat("4", 64))
		upperLocalhostRef := domain.ImageRef("LOCALHOST:5216/agent@sha256:" + strings.Repeat("6", 64))
		dbPath := seedDB(t, func(st *store.Store) {
			raw, err := json.Marshal(domain.InstanceImageSettings{
				Exporter:  localhostRef,
				Review:    ipv6Ref,
				AgentBase: &loopbackNetRef,
			})
			if err != nil {
				t.Fatal(err)
			}
			agentRaw, err := json.Marshal(upperLocalhostRef)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
					Section: domain.InstanceSectionImages, Value: raw, SetBy: "cli:operator",
				}, at); err != nil {
					return err
				}
				_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
					ProjectID: "project-localhost", Section: domain.ProjectSectionAgentImage,
					Value: agentRaw, SetBy: "cli:operator",
				}, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		want := []string{
			"instance setting images.exporter: " + string(localhostRef),
			"instance setting images.review: " + string(ipv6Ref),
			"instance setting images.agent_base: " + string(loopbackNetRef),
			`project "project-localhost" setting agent_image: ` + string(upperLocalhostRef),
		}
		if !slices.Equal(refs, want) {
			t.Fatalf("refs = %v, want %v", refs, want)
		}
	})

	t.Run("references only on another port or non-loopback host do not keep registry", func(t *testing.T) {
		t.Parallel()
		dbPath := seedDB(t, func(st *store.Store) {
			otherPort := "127.0.0.1:521/project@sha256:" + strings.Repeat("7", 64)
			image, err := domain.NewProjectImage(domain.ProjectImageInput{
				Repository: "acme/widgets", RepositoryID: 42,
				CommitSHA:          strings.Repeat("a", 40),
				RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("b", 64)),
				PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
				BaseImageRef:       domain.ImageRef("ghcr.io/acme/base@sha256:" + strings.Repeat("c", 64)),
				ImageRef:           domain.ImageRef(otherPort),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
				return tx.RecordProjectImage(ctx, image)
			}); err != nil {
				t.Fatal(err)
			}
			nonLoopbackSamePort := domain.ImageRef("registry.example:5216/agent-claude@sha256:" + strings.Repeat("a", 64))
			raw, err := json.Marshal(domain.InstanceImageSettings{
				Exporter:  domain.ImageRef("127.0.0.1:5217/exporter@sha256:" + strings.Repeat("8", 64)),
				Review:    domain.ImageRef("ghcr.io/acme/review@sha256:" + strings.Repeat("9", 64)),
				AgentBase: &nonLoopbackSamePort,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Write(ctx, func(tx *store.WriteTx) error {
				_, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
					Section: domain.InstanceSectionImages, Value: raw, SetBy: "cli:operator",
				}, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
		refs, err := projectImageRegistryReferences(ctx, dbPath, registry)
		if err != nil {
			t.Fatalf("projectImageRegistryReferences: %v", err)
		}
		if len(refs) != 0 {
			t.Fatalf("refs = %v, want none", refs)
		}
	})

	t.Run("held daemon lock refuses", func(t *testing.T) {
		t.Parallel()
		dbPath := seedDB(t, func(*store.Store) {})
		lock, err := daemonlock.Acquire(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close() //nolint:errcheck // test cleanup
		_, err = projectImageRegistryReferences(ctx, dbPath, registry)
		if !errors.Is(err, daemonlock.ErrAlreadyRunning) {
			t.Fatalf("err = %v, want ErrAlreadyRunning", err)
		}
	})

	t.Run("incompatible schema refuses", func(t *testing.T) {
		t.Parallel()
		head, err := store.CurrentSchemaVersion()
		if err != nil {
			t.Fatal(err)
		}
		older, err := store.TemplateDatabaseAt(ctx, head-1)
		if err != nil {
			t.Fatal(err)
		}
		dbPath := filepath.Join(t.TempDir(), "old.db")
		if err := os.WriteFile(dbPath, older, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = projectImageRegistryReferences(ctx, dbPath, registry)
		var mismatch *store.SchemaMismatchError
		if !errors.As(err, &mismatch) {
			t.Fatalf("err = %v, want *store.SchemaMismatchError", err)
		}
	})
}

func TestRunProjectImageRegistryCommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("rejects bad usage and invalid ports", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			nil,
			{"list"},
			{"retire"},
			{"retire", "-port", "0"},
			{"retire", "-port", "70000"},
			{"retire", "-port", "5216", "extra"},
		} {
			var stdout, stderr bytes.Buffer
			err := runProjectImageRegistryCommand(ctx, args, &stdout, &stderr,
				func(context.Context, projectimage.RetireOptions) (projectimage.RetireResult, error) {
					t.Fatal("retire should not run on invalid arguments")
					return projectimage.RetireResult{}, nil
				})
			if err == nil {
				t.Errorf("args %v: got nil error, want error", args)
			}
		}
	})

	t.Run("nothing to retire", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		err := runProjectImageRegistryCommand(ctx, []string{"retire", "-port", "5216"}, &stdout, &stderr,
			func(_ context.Context, opts projectimage.RetireOptions) (projectimage.RetireResult, error) {
				if opts.Port != 5216 || opts.DryRun || opts.References == nil || opts.UndoPending == nil {
					t.Fatalf("opts = %+v", opts)
				}
				return projectimage.RetireResult{Port: opts.Port}, nil
			})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(stdout.String(), "nothing to retire") {
			t.Fatalf("stdout = %q, want nothing to retire", stdout.String())
		}
	})

	t.Run("dry run reports nothing deleted and gone databases", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		err := runProjectImageRegistryCommand(ctx, []string{"retire", "-port", "5216", "-dry-run"}, &stdout, &stderr,
			func(_ context.Context, opts projectimage.RetireOptions) (projectimage.RetireResult, error) {
				if !opts.DryRun {
					t.Fatalf("opts.DryRun = false, want true")
				}
				return projectimage.RetireResult{
					Port:          opts.Port,
					ContainerID:   "reg-5216",
					DryRun:        opts.DryRun,
					GoneDatabases: []string{"/gone/a.db"},
				}, nil
			})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		out := stdout.String()
		if !strings.Contains(out, "nothing was deleted") ||
			!strings.Contains(out, "reg-5216") ||
			!strings.Contains(out, "/gone/a.db") {
			t.Fatalf("stdout = %q, want dry-run message with container and gone db", out)
		}
	})

	t.Run("retired prints deleted container and gone databases", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		err := runProjectImageRegistryCommand(ctx, []string{"retire", "-port", "5216"}, &stdout, &stderr,
			func(_ context.Context, opts projectimage.RetireOptions) (projectimage.RetireResult, error) {
				return projectimage.RetireResult{
					Port:          opts.Port,
					ContainerID:   "reg-5216",
					GoneDatabases: []string{"/gone/a.db", "/gone/b.db"},
				}, nil
			})
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		out := stdout.String()
		if !strings.Contains(out, "retired container reg-5216 on port 5216") ||
			!strings.Contains(out, "gone database: /gone/a.db") ||
			!strings.Contains(out, "gone database: /gone/b.db") {
			t.Fatalf("stdout = %q", out)
		}
	})

	t.Run("refusal returns error without printing success", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		want := &projectimage.RetireRefusedError{
			Port:       5216,
			Err:        projectimage.ErrRegistryStillReferenced,
			Database:   "/live/freeside.db",
			References: []string{"project_images: 127.0.0.1:5216/p@sha256:" + strings.Repeat("a", 64)},
		}
		err := runProjectImageRegistryCommand(ctx, []string{"retire", "-port", "5216"}, &stdout, &stderr,
			func(context.Context, projectimage.RetireOptions) (projectimage.RetireResult, error) {
				return projectimage.RetireResult{Port: 5216}, want
			})
		if !errors.Is(err, projectimage.ErrRegistryStillReferenced) || stdout.Len() != 0 {
			t.Fatalf("err = %v, stdout = %q; want refusal and empty stdout", err, stdout.String())
		}
	})
}
