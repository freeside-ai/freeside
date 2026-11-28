package collector

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func WriteClaimsArtifacts(outputDir string, snapshot ClaimsSnapshot) error {
	if outputDir == "" {
		return fmt.Errorf("output directory is required")
	}
	jsonBytes, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return fmt.Errorf("encode claims snapshot: %w", err)
	}
	jsonBytes = append(jsonBytes, '\n')
	reportBytes := []byte(RenderClaimsReport(snapshot))
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if err := writeAtomic(filepath.Join(outputDir, "claims.json"), jsonBytes); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(outputDir, "claims.md"), reportBytes)
}

// RenderClaimsReport prints the evidence with the UNKNOWN entries first. It
// states no finding count or clean verdict over incomplete evidence: the
// findings it lists then cover retained evidence only.
func RenderClaimsReport(snapshot ClaimsSnapshot) string {
	var report bytes.Buffer
	stamp := "2006-01-02T15:04:05.999999999Z07:00"
	fmt.Fprintln(&report, "# Tracker Claim Evidence")
	fmt.Fprintln(&report)
	fmt.Fprintf(&report, "Repository: `%s`  \n", snapshot.Repository)
	fmt.Fprintf(&report, "Collected: `%s` to `%s`\n\n", snapshot.StartedAt.Format(stamp), snapshot.CompletedAt.Format(stamp))
	fmt.Fprintln(&report, "This is evidence for a status pass over the open trackers (`docs/coordination.md`, Tracking Issues). It reports claim states a tracker's text can't show, repairs nothing, and decides no authorization or startability.")
	fmt.Fprintln(&report)

	fmt.Fprintln(&report, "## UNKNOWN")
	fmt.Fprintln(&report)
	if snapshot.Complete {
		fmt.Fprintln(&report, "None.")
	} else {
		fmt.Fprintln(&report, "The evidence is incomplete. A state these entries leave unread is not established, and the sections below come from retained evidence only.")
		fmt.Fprintln(&report)
	}
	for _, unknown := range snapshot.Unknowns {
		fmt.Fprintf(&report, "- **%s** (%s): %s\n", unknown.Code, unknown.Subject, unknown.Detail)
	}
	fmt.Fprintln(&report)

	count := 0
	for _, tracker := range snapshot.Trackers {
		count += len(tracker.Findings)
	}
	fmt.Fprintln(&report, "## Summary")
	fmt.Fprintln(&report)
	switch {
	case !snapshot.Complete:
		fmt.Fprintln(&report, "No finding count or verdict: the evidence is incomplete; see **UNKNOWN**. The findings below come from retained evidence only.")
	case count == 0:
		fmt.Fprintln(&report, "Findings: **0**. No fenced unit holds an active claim, and no listed unit's claim expired without a PR.")
	default:
		fmt.Fprintf(&report, "Findings: **%d**.\n", count)
	}
	fmt.Fprintln(&report)

	fmt.Fprintln(&report, "## Trackers")
	fmt.Fprintln(&report)
	if len(snapshot.Trackers) == 0 {
		fmt.Fprintln(&report, emptyList(snapshot.Complete))
		fmt.Fprintln(&report)
	}
	for _, tracker := range snapshot.Trackers {
		fmt.Fprintf(&report, "### #%d %s\n\n", tracker.Number, tracker.Title)
		fmt.Fprintf(&report, "Open listed units: %s. Fenced in the diagram: %s.\n\n", issueNumberList(tracker.Units), issueNumberList(tracker.Fenced))
		if len(tracker.Findings) == 0 {
			fmt.Fprintln(&report, emptyList(snapshot.Complete))
		}
		for _, finding := range tracker.Findings {
			fmt.Fprintf(&report, "- **%s** #%d %s (`%s`): %s.\n", finding.Code, finding.Unit, finding.Title, finding.State, finding.Detail)
		}
		fmt.Fprintln(&report)
	}
	return report.String()
}
