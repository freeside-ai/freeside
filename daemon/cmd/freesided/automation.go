package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/freeside-ai/freeside/daemon/internal/daemoncompose"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const automationRoute = "/automation"

func runAutomationMain(args []string) {
	if err := runAutomation(context.Background(), args, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "freesided automation:", err)
		os.Exit(1)
	}
}

func runAutomation(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("want inspect, preflight, setup, pause, drain, revoke, resume or transfer")
	}
	f := flag.NewFlagSet("automation", flag.ContinueOnError)
	db := f.String("db", "", "installed daemon database")
	project := f.String("project", "", "project ID")
	repo := f.Int64("repository", 0, "numeric repository ID")
	role := f.String("role", "", "land-approved-prs or merge-cleanup")
	holder := f.String("holder", "", "expected holder digest or none")
	next := f.String("next", "", "admitted holder digest")
	generation := f.Int64("generation", -1, "expected generation")
	revision := f.Int64("revision", -1, "expected control revision")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	q := daemoncompose.AutomationCommand{
		Operation: args[0], Scope: domain.AutomationScope{Project: domain.ProjectID(*project), RepositoryID: *repo, Role: domain.AutomationRole(*role)},
		Holder: domain.Digest(*holder), Next: domain.Digest(*next), Generation: *generation, Revision: *revision,
	}
	if *db == "" || q.Scope.Validate() != nil || f.NArg() != 0 {
		return errors.New("require -db, -project, -repository and -role")
	}
	if q.Operation != "inspect" && q.Operation != "preflight" && (*holder == "" || *generation < 0 || *revision < 0) {
		return errors.New("require -holder, -generation and -revision")
	}
	access, err := openStoreOrControl(*db)
	if err != nil {
		return err
	}
	defer func() { _ = access.Close() }()
	if access.client == nil {
		return errors.New("installed daemon is not running")
	}
	var status daemoncompose.AutomationStatus
	if err = access.client.call(ctx, automationRoute, q, &status); err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(status); err != nil {
		return err
	}
	if q.Operation == "drain" && status.Uncertain > 0 {
		return errors.New("paused with unresolved attempts")
	}
	return nil
}

func (p *pairingControl) registerAutomation(mux *http.ServeMux, controller *daemoncompose.AutomationController) {
	p.handle(mux, automationRoute, func(ctx context.Context, body json.RawMessage) (any, error) {
		q, err := decodeControlPayload[daemoncompose.AutomationCommand](body)
		if err != nil {
			return nil, domain.ErrAutomationDenied
		}
		status, err := controller.Run(ctx, q)
		if err != nil {
			if errors.Is(err, domain.ErrAutomationUnsupported) {
				return nil, domain.ErrAutomationUnsupported
			}
			return nil, domain.ErrAutomationDenied
		}
		return status, nil
	})
}
