package daemoncompose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/macverify"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type MacverifyExecutorConfig struct {
	Root              string
	Slots             []string
	XcodeBuild, Swift string
	PortBase          int
	ListenPort        int
}

func proveHostVerification(
	ctx context.Context, backend *macverify.Backend, recorder macverify.ConformanceRecorder,
) error {
	suite, err := macverify.NewSuite(backend, macverify.SuiteFixture{}, macverify.WithConformanceRecorder(recorder))
	if err != nil {
		return err
	}
	return suite.Full(ctx)
}

func ComposeHostVerificationExecutor(
	ctx context.Context, st *store.Store, cfg MacverifyExecutorConfig, runConformance bool, logger *slog.Logger,
	prove func(context.Context, *macverify.Backend, macverify.ConformanceRecorder) error,
) (*macverify.Backend, error) {
	if cfg.Root == "" {
		return nil, nil
	}
	slots := slices.Sorted(slices.Values(cfg.Slots))
	config := macverify.Config{
		ExecutorRoot:      cfg.Root,
		SandboxProfile:    macverify.DefaultSandboxProfile(),
		PacketFilterRules: macverify.PacketFilterRules(slots),
		Slots:             slots,
		Toolchain:         macverify.Toolchain{XcodeBuild: cfg.XcodeBuild, Swift: cfg.Swift},
		PortBase:          cfg.PortBase,
	}
	if cfg.ListenPort != 0 && config.ReservesPort(cfg.ListenPort) {
		return nil, fmt.Errorf("configure the macOS verification executor: the daemon's listen port %d is a slot's reserved port; choose another -listen port or -macverify-port-base", cfg.ListenPort)
	}
	backend, err := macverify.New(config)
	if err != nil {
		return nil, fmt.Errorf("configure the macOS verification executor: %w", err)
	}
	if runConformance {
		if err := prove(ctx, backend, StoreConformanceRecorder{Store: st, Host: domain.DaemonHostID}); err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("run macOS verification executor conformance: %w", err)
			}
			return nil, &HostCheckError{
				Check:    "host_verification_conformance",
				Evidence: "the macOS verification executor failed its conformance pass: " + err.Error(),
				Fix: "repair the executor with sudo freesided macverify install, as daemon/README.md's " +
					"Install the macOS Verification Executor describes, or clear the macos_verification section",
				Err: err,
			}
		}
		return backend, nil
	}
	var (
		record domain.BackendConformance
		found  bool
	)
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		record, found, err = tx.LatestBackendConformance(ctx, domain.DaemonHostID, domain.BackendCredentialFreeHostVerification)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read macOS verification executor conformance: %w", err)
	}
	digest := backend.ConfigurationDigest()
	switch {
	case !found:
		warnUndeclaredHostVerification(logger, digest, "no conformance record")
	case record.Outcome != domain.ConformancePassed || record.ConfigurationDigest != digest:
		warnUndeclaredHostVerification(logger, digest, fmt.Sprintf(
			"the latest conformance record is %s for configuration %s", record.Outcome, record.ConfigurationDigest))
	default:
		if err := backend.RestoreConformance(record); err != nil {
			if !errors.Is(err, macverify.ErrHostUnsupported) {
				return nil, fmt.Errorf("restore macOS verification executor conformance: %w", err)
			}
			warnUndeclaredHostVerification(logger, digest, err.Error())
		}
	}
	return backend, nil
}

func warnUndeclaredHostVerification(logger *slog.Logger, digest domain.Digest, why string) {
	if logger == nil {
		return
	}
	logger.Warn("macOS verification executor declares nothing; unattended admission refuses macos_host recipe commands until a pass under -run-conformance",
		"configuration_digest", digest, "reason", why)
}
