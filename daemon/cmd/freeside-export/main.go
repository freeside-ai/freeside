package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"

	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/liveread"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "freeside-export:", err)
		os.Exit(exitCode(err))
	}
}

func exitCode(err error) int {
	switch {
	case errors.Is(err, liveread.ErrSymlink):
		return 3
	case errors.Is(err, liveread.ErrNotRegular):
		return 4
	default:
		return 1
	}
}

func run(args []string, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "live-read" {
		return runLiveRead(args[1:], os.Stdout)
	}
	flags := flag.NewFlagSet("freeside-export", flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", export.HelperWorkspaceDir, "read-only workspace mount to export")
	out := flags.String("out", export.HelperHandoffDir, "output directory for the manifest and content blobs")
	defaults := export.DefaultOptions()
	maxBlobBytes := flags.Int64("max-blob-bytes", defaults.MaxBlobBytes,
		"largest file that still gets a content blob; larger files are recorded blob_omitted; 0 disables the cap")
	maxTotalBlobBytes := flags.Int64("max-total-blob-bytes", defaults.MaxTotalBlobBytes,
		"aggregate bytes written under blobs/ before further blobs are recorded blob_omitted; 0 disables the cap")
	maxBlobs := flags.Int("max-blobs", defaults.MaxBlobs,
		"distinct blobs written under blobs/ before further files are recorded blob_omitted; 0 disables the cap")
	maxEntries := flags.Int("max-entries", defaults.MaxEntries,
		"fail the export when the walk touches more names (files and directories) than this; 0 disables the cap")
	maxEvidenceBlobBytes := flags.Int64("max-evidence-blob-bytes", defaults.MaxEvidenceBlobBytes,
		"largest evidence source that still gets a blob; a larger source fails the export (evidence blobs cannot be omitted); 0 disables the cap")
	maxEvidenceTotalBytes := flags.Int64("max-evidence-total-bytes", defaults.MaxEvidenceTotalBytes,
		"aggregate bytes written under evidence/ before an evidence source fails the export; 0 disables the cap")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}

	m, err := export.Export(os.DirFS(*workspace), *out, export.Options{
		MaxBlobBytes:          *maxBlobBytes,
		MaxTotalBlobBytes:     *maxTotalBlobBytes,
		MaxBlobs:              *maxBlobs,
		MaxEntries:            *maxEntries,
		MaxEvidenceBlobBytes:  *maxEvidenceBlobBytes,
		MaxEvidenceTotalBytes: *maxEvidenceTotalBytes,
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "exported %d entries to %s\n", len(m.Entries), *out)
	return nil
}

func runLiveRead(args []string, stdout io.Writer) error {
	if len(args) != 3 {
		return fmt.Errorf("usage: freeside-export live-read <path> <offset> <limit>")
	}
	filePath := args[0]
	if !path.IsAbs(filePath) {
		return fmt.Errorf("live-read: path %q must be absolute", filePath)
	}
	offset, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || offset < 0 {
		return fmt.Errorf("live-read: invalid offset %q", args[1])
	}
	limit, err := strconv.Atoi(args[2])
	if err != nil || limit <= 0 {
		return fmt.Errorf("live-read: invalid limit %q", args[2])
	}
	return liveread.Read(stdout, filePath, offset, limit)
}
