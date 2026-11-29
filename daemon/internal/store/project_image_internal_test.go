package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func testProjectImage(t *testing.T) domain.ProjectImage {
	t.Helper()
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: "freeasinbird/gh-imgup", RepositoryID: 1278475858,
		CommitSHA:          "6ab4e3dff2be53f74bde9b8b3150290775152f9f",
		RecipeDigest:       domain.Digest("sha256:" + strings.Repeat("c", 64)),
		PreparationCommand: []string{"/usr/local/bin/freeside-project-prepare"},
		BaseImageRef:       domain.ImageRef("example.test/base@sha256:" + strings.Repeat("a", 64)),
		ImageRef:           domain.ImageRef("example.test/project@sha256:" + strings.Repeat("b", 64)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func openProjectImageStore(t *testing.T) *Store {
	t.Helper()
	s := openTemplateStoreAt(t, filepath.Join(t.TempDir(), "store.db"), Options{})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func TestProjectImageRoundTripAndReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openProjectImageStore(t)
	image := testProjectImage(t)
	before, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.RecordProjectImage(ctx, image); err != nil {
			return err
		}
		return tx.RecordProjectImage(ctx, image)
	}); err != nil {
		t.Fatalf("record/replay: %v", err)
	}
	after, err := s.ServerState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != before.Revision {
		t.Fatalf("internal project-image record bumped revision %d -> %d", before.Revision, after.Revision)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		got, err := tx.GetProjectImage(ctx, image.ID)
		if err != nil {
			return err
		}
		if got.ID != image.ID || got.ImageRef != image.ImageRef {
			t.Fatalf("round trip = %+v, want %+v", got, image)
		}
		list, err := tx.ListProjectImages(ctx, image.RepositoryID)
		if err != nil {
			return err
		}
		if len(list) != 1 || list[0].ID != image.ID {
			t.Fatalf("list = %+v, want one image %s", list, image.ID)
		}
		recorded, err := tx.ProjectImageRefRecorded(ctx, image.ImageRef)
		if err != nil {
			return err
		}
		if !recorded {
			t.Fatalf("global image ref %q was not reported as recorded", image.ImageRef)
		}
		missing, err := tx.ProjectImageRefRecorded(
			ctx, domain.ImageRef("example.test/project@sha256:"+strings.Repeat("d", 64)))
		if err != nil {
			return err
		}
		if missing {
			t.Fatal("unrecorded global image ref was reported as recorded")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGetProjectImageByRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openProjectImageStore(t)
	image := testProjectImage(t)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordProjectImage(ctx, image)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		got, found, err := tx.GetProjectImageByRef(ctx, image.ImageRef)
		if err != nil {
			return err
		}
		if !found || got.ID != image.ID || got.CommitSHA != image.CommitSHA {
			t.Fatalf("by-ref lookup = (%+v, %v), want image %s", got, found, image.ID)
		}
		_, found, err = tx.GetProjectImageByRef(
			ctx, domain.ImageRef("example.test/project@sha256:"+strings.Repeat("e", 64)))
		if err != nil {
			return err
		}
		if found {
			t.Fatal("unrecorded image ref reported as found")
		}
		if _, _, err := tx.GetProjectImageByRef(ctx, ""); err == nil {
			t.Fatal("empty image ref was accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectImageImmutableConflictAndTampering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openProjectImageStore(t)
	image := testProjectImage(t)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordProjectImage(ctx, image)
	}); err != nil {
		t.Fatal(err)
	}

	changed, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: image.Repository, RepositoryID: image.RepositoryID,
		CommitSHA:    "0123456789abcdef0123456789abcdef01234567",
		RecipeDigest: image.RecipeDigest, PreparationCommand: image.PreparationCommand,
		BaseImageRef: image.BaseImageRef, ImageRef: image.ImageRef,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		return tx.RecordProjectImage(ctx, changed)
	}); !errors.Is(err, ErrImmutableConflict) {
		t.Fatalf("conflicting provenance for one image ref = %v, want ErrImmutableConflict", err)
	}

	if _, err := s.db.ExecContext(ctx,
		`UPDATE project_images SET body = json_set(body, '$.repository_id', 7) WHERE id = ?`,
		image.ID); err != nil {
		t.Fatal(err)
	}
	err = s.Read(ctx, func(tx *ReadTx) error {
		_, err := tx.GetProjectImage(ctx, image.ID)
		return err
	})
	if !errors.Is(err, domain.ErrProjectImageInconsistent) {
		t.Fatalf("tampered project image read = %v, want identity rejection", err)
	}
}

func testProjectImageWithEnvironment(t *testing.T) domain.ProjectImage {
	t.Helper()
	legacy := testProjectImage(t)
	image, err := domain.NewProjectImage(domain.ProjectImageInput{
		Repository: legacy.Repository, RepositoryID: legacy.RepositoryID,
		CommitSHA: legacy.CommitSHA, RecipeDigest: legacy.RecipeDigest,
		PreparationCommand: legacy.PreparationCommand,
		BaseImageRef:       legacy.BaseImageRef,
		ImageRef:           domain.ImageRef("example.test/project@sha256:" + strings.Repeat("d", 64)),
		Environment: &domain.ProjectImageEnvironment{
			PackageJSONSHA256: strings.Repeat("1", 64),
			PackageLockSHA256: strings.Repeat("2", 64),
			PreparationDigest: domain.Digest("sha256:" + strings.Repeat("3", 64)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func projectImageEnvironmentColumn(t *testing.T, s *Store, id domain.Digest) sql.NullString {
	t.Helper()
	var column sql.NullString
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT environment_digest FROM project_images WHERE id = ?`, id).Scan(&column); err != nil {
		t.Fatal(err)
	}
	return column
}

func TestProjectImageEnvironmentRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openProjectImageStore(t)
	legacy, image := testProjectImage(t), testProjectImageWithEnvironment(t)
	if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
		if err := tx.RecordProjectImage(ctx, legacy); err != nil {
			return err
		}
		if err := tx.RecordProjectImage(ctx, image); err != nil {
			return err
		}
		return tx.RecordProjectImage(ctx, image)
	}); err != nil {
		t.Fatalf("record/replay: %v", err)
	}
	wantDigest, err := image.Environment.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if column := projectImageEnvironmentColumn(t, s, image.ID); !column.Valid ||
		column.String != string(wantDigest) {
		t.Fatalf("environment_digest = %+v, want %s", column, wantDigest)
	}
	if column := projectImageEnvironmentColumn(t, s, legacy.ID); column.Valid {
		t.Fatalf("legacy environment_digest = %+v, want NULL", column)
	}
	if err := s.Read(ctx, func(tx *ReadTx) error {
		got, found, err := tx.GetProjectImageByRef(ctx, image.ImageRef)
		if err != nil {
			return err
		}
		if !found || got.ID != image.ID || got.Environment == nil ||
			*got.Environment != *image.Environment {
			t.Fatalf("round trip = (%+v, %v), want environment %+v", got, found, *image.Environment)
		}
		gotLegacy, err := tx.GetProjectImage(ctx, legacy.ID)
		if err != nil {
			return err
		}
		if gotLegacy.Environment != nil {
			t.Fatalf("legacy round trip gained environment %+v", *gotLegacy.Environment)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Compatibility evidence lives in the body and is mirrored by one column. A
// row altered through either alone must not reconstruct, in either direction:
// evidence stripped from a record that had it, or grafted onto one that did
// not.
func TestProjectImageEnvironmentTamperingFailsClosed(t *testing.T) {
	t.Parallel()
	legacy, image := testProjectImage(t), testProjectImageWithEnvironment(t)
	other := domain.ProjectImageEnvironment{
		PackageJSONSHA256: strings.Repeat("9", 64),
		PackageLockSHA256: image.Environment.PackageLockSHA256,
		PreparationDigest: image.Environment.PreparationDigest,
	}
	otherDigest, err := other.Digest()
	if err != nil {
		t.Fatal(err)
	}
	otherBody, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		target domain.ProjectImage
		query  string
		args   []any
		want   error
	}{
		{
			"column cleared", image,
			`UPDATE project_images SET environment_digest = NULL WHERE id = ?`, nil,
			errRowInconsistent,
		},
		{
			"column replaced", image,
			`UPDATE project_images SET environment_digest = ? WHERE id = ?`,
			[]any{string(otherDigest)},
			errRowInconsistent,
		},
		{
			"column grafted onto a legacy row", legacy,
			`UPDATE project_images SET environment_digest = ? WHERE id = ?`,
			[]any{string(otherDigest)},
			errRowInconsistent,
		},
		{
			"body environment stripped", image,
			`UPDATE project_images SET body = json_set(body, '$.environment', NULL),
				environment_digest = NULL WHERE id = ?`, nil,
			domain.ErrProjectImageInconsistent,
		},
		{
			"body environment replaced with its column", image,
			`UPDATE project_images SET body = json_set(body, '$.environment', json(?)),
				environment_digest = ? WHERE id = ?`,
			[]any{string(otherBody), string(otherDigest)},
			domain.ErrProjectImageInconsistent,
		},
		{
			"body environment grafted onto a legacy row with its column", legacy,
			`UPDATE project_images SET body = json_set(body, '$.environment', json(?)),
				environment_digest = ? WHERE id = ?`,
			[]any{string(otherBody), string(otherDigest)},
			domain.ErrProjectImageInconsistent,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := openProjectImageStore(t)
			if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
				return tx.RecordProjectImage(ctx, tc.target)
			}); err != nil {
				t.Fatal(err)
			}
			result, err := s.db.ExecContext(ctx, tc.query, append(tc.args, tc.target.ID)...)
			if err != nil {
				t.Fatal(err)
			}
			if changed, err := result.RowsAffected(); err != nil || changed != 1 {
				t.Fatalf("tamper changed %d rows (%v), want 1", changed, err)
			}
			err = s.Read(ctx, func(tx *ReadTx) error {
				_, _, err := tx.GetProjectImageByRef(ctx, tc.target.ImageRef)
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("tampered read = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestProjectImageRefsOnRegistry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openProjectImageStore(t)
	recordRef := func(ref string) domain.ImageRef {
		t.Helper()
		base := testProjectImage(t)
		image, err := domain.NewProjectImage(domain.ProjectImageInput{
			Repository: base.Repository, RepositoryID: base.RepositoryID,
			CommitSHA: base.CommitSHA, RecipeDigest: base.RecipeDigest,
			PreparationCommand: base.PreparationCommand, BaseImageRef: base.BaseImageRef,
			ImageRef: domain.ImageRef(ref),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteInternal(ctx, func(tx *InternalTx) error {
			return tx.RecordProjectImage(ctx, image)
		}); err != nil {
			t.Fatal(err)
		}
		return image.ImageRef
	}
	port5216First := recordRef("127.0.0.1:5216/project-a@sha256:" + strings.Repeat("1", 64))
	port521 := recordRef("127.0.0.1:521/project-b@sha256:" + strings.Repeat("2", 64))
	shared := recordRef("ghcr.io/acme/project-c@sha256:" + strings.Repeat("3", 64))
	port5216Second := recordRef("127.0.0.1:5216/project-d@sha256:" + strings.Repeat("4", 64))

	if err := s.Read(ctx, func(tx *ReadTx) error {
		got5216, err := tx.ProjectImageRefsOnRegistry(ctx, "127.0.0.1:5216")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{port5216First, port5216Second}; !slices.Equal(got5216, want) {
			t.Errorf("5216 refs = %v, want %v", got5216, want)
		}
		got521, err := tx.ProjectImageRefsOnRegistry(ctx, "127.0.0.1:521")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{port521}; !slices.Equal(got521, want) {
			t.Errorf("521 refs = %v, want %v", got521, want)
		}
		gotShared, err := tx.ProjectImageRefsOnRegistry(ctx, "ghcr.io/acme")
		if err != nil {
			return err
		}
		if want := []domain.ImageRef{shared}; !slices.Equal(gotShared, want) {
			t.Errorf("shared refs = %v, want %v", gotShared, want)
		}
		gotWildcard, err := tx.ProjectImageRefsOnRegistry(ctx, "127.0.0.1:521_")
		if err != nil {
			return err
		}
		if len(gotWildcard) != 0 {
			t.Errorf("wildcard refs = %v, want none", gotWildcard)
		}
		if _, err := tx.ProjectImageRefsOnRegistry(ctx, ""); err == nil {
			t.Error("empty registry was accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
