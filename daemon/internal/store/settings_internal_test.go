package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestSettingsRevisionReadFailsWhenItsColumnsDisagreeWithItsBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		tamper string
		read   func(*ReadTx) error
	}{
		"instance section": {
			tamper: `UPDATE instance_settings_revisions SET section = 'images'`,
			read:   func(tx *ReadTx) error { _, err := tx.InstanceSettingsRevisions(ctx); return err },
		},
		"project section": {
			tamper: `UPDATE project_settings_revisions SET section = 'allowed_paths'`,
			read: func(tx *ReadTx) error {
				_, err := tx.ProjectSettingsRevisions(ctx, "project-a")
				return err
			},
		},
		"project body": {
			tamper: `UPDATE project_settings_revisions SET body = '{'`,
			read: func(tx *ReadTx) error {
				_, err := tx.ProjectSettingsRevisions(ctx, "project-a")
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := openProjectImageStore(t)
			if err := st.Write(ctx, func(tx *WriteTx) error {
				if _, err := tx.AppendInstanceSettingsRevision(ctx, domain.InstanceSettingsInput{
					Section: domain.InstanceSectionSeedRoot, Value: json.RawMessage(`"/rig/seed"`), SetBy: "cli:operator",
				}, at); err != nil {
					return err
				}
				_, err := tx.AppendProjectSettingsRevision(ctx, domain.ProjectSettingsInput{
					ProjectID: "project-a", Section: domain.ProjectSectionEnabled,
					Value: json.RawMessage(`{"enabled":true}`), SetBy: "cli:operator",
				}, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, tc.tamper); err != nil {
				t.Fatal(err)
			}
			if err := st.Read(ctx, tc.read); !errors.Is(err, errRowInconsistent) {
				t.Errorf("read after %q = %v, want errRowInconsistent", tc.tamper, err)
			}
		})
	}
}
