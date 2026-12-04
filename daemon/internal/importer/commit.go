package importer

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/export"
)

const nullOID = "0000000000000000000000000000000000000000"

func buildCommit(ctx context.Context, g *gitRunner, opts Options, changes []plannedChange) (treeSHA, commitSHA string, err error) {
	return buildCommitGroups(ctx, g, opts, []resolvedCommitGroup{{message: opts.CommitMessage, changes: changes}}, changes)
}

func buildCommitPlan(ctx context.Context, g *gitRunner, opts Options, groups []resolvedCommitGroup, changes []plannedChange) (treeSHA, commitSHA string, err error) {
	nonEmpty := make([]resolvedCommitGroup, 0, len(groups))
	for _, group := range groups {
		if len(group.changes) == 0 {
			continue
		}
		group.message = labelAgentMessage(group.message)
		nonEmpty = append(nonEmpty, group)
	}
	if len(nonEmpty) == 0 {
		return "", "", fmt.Errorf("resolved commit plan has no non-empty groups: %w", ErrTreeMismatch)
	}
	return buildCommitGroups(ctx, g, opts, nonEmpty, changes)
}

func buildCommitGroups(ctx context.Context, g *gitRunner, opts Options, groups []resolvedCommitGroup, allChanges []plannedChange) (treeSHA, commitSHA string, err error) {
	oldRef := ""
	if opts.ImportRef != "" {
		oldRef, err = g.refValue(ctx, opts.ImportRef)
		if err != nil {
			return "", "", err
		}
	}
	if err := g.readTree(ctx, opts.BaseSHA); err != nil {
		return "", "", err
	}
	var digests []export.Digest
	seen := make(map[export.Digest]struct{})
	expected := make(map[export.Digest]blobInfo)
	for _, c := range allChanges {
		if c.oid == "" || c.fromBase {
			continue
		}
		if _, ok := seen[c.digest]; ok {
			continue
		}
		seen[c.digest] = struct{}{}
		digests = append(digests, c.digest)
		expected[c.digest] = blobInfo{size: c.size, gitOID: c.oid, verifiedPath: c.verifiedPath}
	}
	ingested, err := g.ingestBlobs(ctx, digests, expected)
	if err != nil {
		return "", "", err
	}
	parent := opts.BaseSHA
	var cumulative []plannedChange
	for i, group := range groups {
		if opts.constructionHook != nil {
			if err := opts.constructionHook(i); err != nil {
				return "", "", fmt.Errorf("construct commit-plan group %d: %w", i+1, err)
			}
		}
		records, err := indexRecords(group.changes, ingested)
		if err != nil {
			return "", "", err
		}
		if err := g.applyIndex(ctx, records); err != nil {
			return "", "", err
		}
		treeSHA, err = g.writeTree(ctx)
		if err != nil {
			return "", "", err
		}
		cumulative = append(cumulative, group.changes...)
		sort.Slice(cumulative, func(i, j int) bool { return cumulative[i].path < cumulative[j].path })
		if err := verifyTreeMatchesChanges(ctx, g, opts.BaseSHA, treeSHA, cumulative); err != nil {
			return "", "", err
		}
		commitSHA, err = g.commitTree(ctx, treeSHA, parent, group.message)
		if err != nil {
			return "", "", err
		}
		parent = commitSHA
	}
	if err := verifyTreeMatchesChanges(ctx, g, opts.BaseSHA, treeSHA, allChanges); err != nil {
		return "", "", err
	}
	if opts.ImportRef != "" {
		if opts.beforeRefUpdate != nil {
			if err := opts.beforeRefUpdate(); err != nil {
				return "", "", fmt.Errorf("before import-ref update: %w", err)
			}
		}
		if err := g.updateRefCAS(ctx, opts.ImportRef, commitSHA, oldRef); err != nil {
			return "", "", err
		}
	}
	return treeSHA, commitSHA, nil
}

func indexRecords(changes []plannedChange, ingested map[export.Digest]string) ([]string, error) {
	records := make([]string, 0, len(changes))
	for _, c := range changes {
		switch c.kind {
		case ChangeAdded, ChangeModified:
			if c.oid == "" {
				return nil, fmt.Errorf("change %q has no verified content: %w", c.path, ErrTreeMismatch)
			}
			if !c.fromBase && ingested[c.digest] != c.oid {
				return nil, fmt.Errorf("blob %s ingested as %s, derivation expected %s: %w", c.digest, ingested[c.digest], c.oid, ErrTreeMismatch)
			}
			records = append(records, c.mode+" "+c.oid+"\t"+c.path)
		case ChangeDeleted:
			records = append(records, "0 "+nullOID+"\t"+c.path)
		}
	}
	return records, nil
}

func verifyTreeMatchesChanges(ctx context.Context, g *gitRunner, baseSHA, treeSHA string, changes []plannedChange) error {
	recs, err := g.diffTree(ctx, baseSHA, treeSHA)
	if err != nil {
		return err
	}
	if len(recs) != len(changes) {
		return fmt.Errorf("tree differs from base in %d paths, derivation planned %d: %w", len(recs), len(changes), ErrTreeMismatch)
	}
	planned := make(map[string]plannedChange, len(changes))
	for _, c := range changes {
		planned[c.path] = c
	}
	for _, r := range recs {
		c, ok := planned[r.path]
		if !ok {
			return fmt.Errorf("tree changes unplanned path %q: %w", r.path, ErrTreeMismatch)
		}
		if r.status != diffStatus(c.kind) {
			return fmt.Errorf("path %q has status %s, planned %s: %w", r.path, r.status, c.kind, ErrTreeMismatch)
		}
		wantMode, wantOID := c.mode, c.oid
		if c.kind == ChangeDeleted {
			wantMode, wantOID = "000000", nullOID
		}
		if r.newMode != wantMode || r.newOID != wantOID {
			return fmt.Errorf("path %q became %s %s, planned %s %s: %w", r.path, r.newMode, r.newOID, wantMode, wantOID, ErrTreeMismatch)
		}
	}
	return nil
}

func diffStatus(k ChangeKind) string {
	switch k {
	case ChangeAdded:
		return "A"
	case ChangeModified:
		return "M"
	case ChangeDeleted:
		return "D"
	}
	return "?"
}

func importRefValid(ref string) bool {
	return strings.HasPrefix(ref, "refs/") && !strings.ContainsAny(ref, " ~^:?*[\\\n")
}
