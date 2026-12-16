package daemoncompose

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func MissingContainerCLIOnly(err error) *MissingContainerCLIError {
	for err != nil {
		switch e := err.(type) { //nolint:errorlint // only a single-cause chain may carry the missing CLI
		case *MissingContainerCLIError:
			return e
		case interface{ Unwrap() []error }:
			causes := e.Unwrap()
			if len(causes) != 1 {
				return nil
			}
			err = causes[0]
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			return nil
		}
	}
	return nil
}

func ContainerCLIWorthRetrying(
	ctx context.Context, st *store.Store, missing *MissingContainerCLIError,
) (bool, error) {
	var configured, exporter string
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		instance, err := readInstanceRunSettings(ctx, tx)
		configured, exporter = instance.Instance.HostTools.Container, string(instance.Instance.Images.Exporter)
		return err
	}); err != nil {
		return false, fmt.Errorf("read the configured container CLI path: %w", err)
	}
	if configured != missing.Path {
		return true, nil
	}
	if checkContainerCLI(configured) != nil {
		return false, nil
	}
	return containerSystemAnswers(CheckImageInStore(ctx, configured, exporter)), nil
}

type ContainerCLIRecheck struct {
	path string

	mu   sync.Mutex
	last time.Time
}

type ContainerCLIRecheckStatus struct {
	Check       string     `json:"check"`
	Path        string     `json:"path"`
	LastAttempt *time.Time `json:"last_attempt"`
}

func newContainerCLIRecheck(missing *MissingContainerCLIError) *ContainerCLIRecheck {
	if missing == nil {
		return nil
	}
	return &ContainerCLIRecheck{path: missing.Path}
}

func (r *ContainerCLIRecheck) Observe(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.last = at.UTC()
}

func (r *ContainerCLIRecheck) status() *ContainerCLIRecheckStatus {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	status := &ContainerCLIRecheckStatus{Check: "host_tools.container", Path: r.path}
	if !r.last.IsZero() {
		last := r.last
		status.LastAttempt = &last
	}
	return status
}
