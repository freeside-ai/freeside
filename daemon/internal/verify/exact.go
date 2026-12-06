package verify

import (
	"context"
	"fmt"
	"os"
)

func MaterializeExact(
	ctx context.Context,
	gitPath, repositoryDir, commitSHA, destination string,
) error {
	scratch, err := os.MkdirTemp("", "freeside-materialize-")
	if err != nil {
		return fmt.Errorf("create materialization scratch: %w", err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	g, err := newGitRunner(ctx, gitPath, repositoryDir, scratch)
	if err != nil {
		return err
	}
	defer g.close()
	return g.materialize(ctx, commitSHA, destination)
}
