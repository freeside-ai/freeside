package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/freeside-ai/freeside/daemon/internal/daemonlock"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/projectimage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

func runProjectImageRegistryMain(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runProjectImageRegistryCommand(ctx, args, os.Stdout, os.Stderr, projectimage.RetireRegistry); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "freesided project-image-registry:", err)
		os.Exit(1)
	}
}

func runProjectImageRegistryCommand(
	ctx context.Context,
	args []string,
	stdout, stderr io.Writer,
	retire func(context.Context, projectimage.RetireOptions) (projectimage.RetireResult, error),
) error {
	if len(args) == 0 || args[0] != "retire" {
		return errors.New("usage: freesided project-image-registry retire -port <port> [-dry-run] [-container-bin <path>]")
	}
	flags := flag.NewFlagSet("freesided project-image-registry retire", flag.ContinueOnError)
	flags.SetOutput(stderr)
	port := flags.Int("port", 0, "loopback registry port to retire (required, 1-65535)")
	dryRun := flags.Bool("dry-run", false, "report whether the registry can be retired without deleting anything")
	containerBin := flags.String("container-bin", "container", "Apple container CLI path")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments: %v", flags.Args())
	}
	if *port < 1 || *port > 65535 {
		return errors.New("-port is required and must be between 1 and 65535")
	}
	result, err := retire(ctx, projectimage.RetireOptions{
		ContainerPath: *containerBin,
		Port:          *port,
		DryRun:        *dryRun,
		References:    projectImageRegistryReferences,
		UndoPending:   store.UpdateUndoPending,
	})
	if err != nil {
		return err
	}
	if result.ContainerID == "" {
		_, err = fmt.Fprintf(stdout, "no retained project-image registry on port %d; nothing to retire\n", result.Port)
		return err
	}
	if result.DryRun {
		if _, err := fmt.Fprintf(stdout, "dry run: would retire container %s on port %d (nothing was deleted)\n",
			result.ContainerID, result.Port); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(stdout, "retired container %s on port %d\n",
			result.ContainerID, result.Port); err != nil {
			return err
		}
	}
	for _, db := range result.GoneDatabases {
		if _, err := fmt.Fprintf(stdout, "gone database: %s\n", db); err != nil {
			return err
		}
	}
	return nil
}

// projectImageRegistryReferences inspects one Freeside database for any
// recorded image or current stored setting that relies on registry. It takes
// the database's daemon lock (refusing a live daemon), opens the database
// read-only (refusing a schema mismatch), and checks project_images rows,
// admitted_agent_bases rows, instance images settings (exporter, review,
// agent_base), and every project's agent_image setting (enabled or not).
func projectImageRegistryReferences(
	ctx context.Context, databasePath, registry string,
) (refs []string, retErr error) {
	lock, err := daemonlock.Acquire(databasePath)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, lock.Close()) }()

	st, err := store.OpenReadOnly(ctx, databasePath, store.Options{})
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, st.Close()) }()

	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		projectRefs, err := tx.ProjectImageRefsOnRegistry(ctx, registry)
		if err != nil {
			return err
		}
		for _, ref := range projectRefs {
			refs = append(refs, fmt.Sprintf("project_images: %s", ref))
		}
		baseRefs, err := tx.AdmittedAgentBaseRefsOnRegistry(ctx, registry)
		if err != nil {
			return err
		}
		for _, ref := range baseRefs {
			refs = append(refs, fmt.Sprintf("admitted_agent_bases: %s", ref))
		}
		instanceRecord, err := tx.InstanceSettingsRecord(ctx)
		if err != nil {
			return err
		}
		images, set, err := instanceRecord.Images()
		if err != nil {
			return err
		}
		if set {
			if imageRefOnRegistry(images.Exporter, registry) {
				refs = append(refs, fmt.Sprintf("instance setting images.exporter: %s", images.Exporter))
			}
			if imageRefOnRegistry(images.Review, registry) {
				refs = append(refs, fmt.Sprintf("instance setting images.review: %s", images.Review))
			}
			if images.AgentBase != nil && imageRefOnRegistry(*images.AgentBase, registry) {
				refs = append(refs, fmt.Sprintf("instance setting images.agent_base: %s", *images.AgentBase))
			}
		}
		projects, err := tx.SettingsProjects(ctx)
		if err != nil {
			return err
		}
		for _, project := range projects {
			record, err := tx.ProjectSettingsRecord(ctx, project)
			if err != nil {
				return err
			}
			agentImage, set, err := record.AgentImage()
			if err != nil {
				return err
			}
			if set && imageRefOnRegistry(agentImage, registry) {
				refs = append(refs, fmt.Sprintf("project %q setting agent_image: %s", project, agentImage))
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return refs, nil
}

// imageRefOnRegistry reports whether a stored image setting references an
// image served by registry. When registry is a loopback host:port it also
// matches any loopback alias of the same port (localhost in any case, any
// 127.0.0.0/8 address, or [::1]), following projectimage.ValidateRegistry's
// loopback rule.
func imageRefOnRegistry(ref domain.ImageRef, registry string) bool {
	if strings.HasPrefix(string(ref), registry+"/") {
		return true
	}
	targetHost, targetPort, err := net.SplitHostPort(registry)
	if err != nil || !isLoopbackHost(targetHost) {
		return false
	}
	hostPort, _, hasSlash := strings.Cut(string(ref), "/")
	if !hasSlash {
		return false
	}
	refHost, refPort, err := net.SplitHostPort(hostPort)
	if err != nil {
		return false
	}
	return refPort == targetPort && isLoopbackHost(refHost)
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}
