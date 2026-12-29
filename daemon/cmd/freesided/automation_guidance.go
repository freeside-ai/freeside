package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
	sg "github.com/freeside-ai/freeside/daemon/internal/skillguidance"
	"github.com/freeside-ai/freeside/daemon/internal/store"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func runGuidanceMain(args []string) {
	if err := runGuidance(context.Background(), args, os.Stdin, os.Stdout, publish.NewGuidanceReader().Fetch); err != nil {
		fmt.Fprintln(os.Stderr, "freesided automation-guidance:", err)
		os.Exit(1)
	}
}

func decodeGuidance(in io.Reader, dst any, limit strictjson.Limit) error {
	var raw bytes.Buffer
	if err := strictjson.DecodeReader(io.TeeReader(in, &raw), dst, strictjson.RejectInvalidUTF8, limit); err != nil {
		return sg.ErrInvalid
	}
	return strictjson.RejectDuplicateJSONKeys(raw.Bytes())
}

func runGuidance(ctx context.Context, args []string, in io.Reader, out io.Writer, fetch store.GuidanceFetch) (err error) {
	f := flag.NewFlagSet("automation-guidance", flag.ContinueOnError)
	db := f.String("db", "", "stopped daemon database")
	project := f.String("project", "", "registered project")
	repo := f.Int64("repository-id", 0, "target repository ID")
	role := f.String("role", "", "land-approved-prs or merge-cleanup")
	pin := f.String("snapshot", "", "older pinned snapshot to revalidate")
	if err := f.Parse(args); err != nil {
		return err
	}
	scope := domain.AutomationScope{Project: domain.ProjectID(*project), RepositoryID: *repo, Role: domain.AutomationRole(*role)}
	if *db == "" || scope.Validate() != nil || f.NArg() != 1 || (*pin != "") != (f.Arg(0) == "revalidate") {
		return errors.New("provide -db, -project, -repository-id, -role and enroll, inspect, refresh, revalidate (with -snapshot), rollback or reactivate")
	}
	path, err := canonicalDatabasePath(*db)
	if err != nil {
		return err
	}
	lock, err := acquireAppAuthority(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	handle, client, err := openCommandStore(ctx, path, store.Options{}, storeExisting)
	if err != nil {
		return err
	}
	if client != nil {
		return errors.New("stop the daemon before managing automation guidance")
	}
	defer func() { err = errors.Join(err, handle.Close()) }()
	st := handle.store
	action := f.Arg(0)
	switch action {
	case "enroll":
		var p sg.Policy
		if decodeGuidance(in, &p, 65536) != nil || p.Holder.Scope != scope {
			return sg.ErrInvalid
		}
		err = st.WriteInternal(ctx, func(tx *store.InternalTx) error { return tx.EnrollGuidance(ctx, p) })
	case "refresh", "revalidate":
		err = st.RefreshGuidance(ctx, scope, fetch, store.GuidanceUpdate{Revalidate: domain.Digest(*pin)})
	case "rollback", "reactivate":
		var a sg.Authorization
		if decodeGuidance(in, &a, 8192) != nil || a.Decision.Action != action {
			return sg.ErrInvalid
		}
		err = st.RefreshGuidance(ctx, scope, fetch, store.GuidanceUpdate{Decision: &a})
	case "inspect":
	default:
		return errors.New("unknown guidance action")
	}
	if err != nil {
		return err
	}
	return st.Read(ctx, func(tx *store.ReadTx) error {
		status, err := tx.GuidanceStatus(ctx, scope)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(status)
	})
}
