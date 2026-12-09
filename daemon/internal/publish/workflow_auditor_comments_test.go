package publish_test

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const commentedWorkflowYAML = `# Publishes releases.
name: publish # shown in the Actions tab
on:
  pull_request:
permissions:
  contents: write
  id-token: write
  packages: write
jobs:
  # The one publishing job.
  publish:
    runs-on: [self-hosted, linux]
    environment: production
    steps:
      - uses: actions/download-artifact@v4 # pinned by tag
      - run: echo "${{ secrets.DEPLOY_KEY }}"
`

const commentedActionYAML = `# Release helper.
name: release # display name
runs:
  using: composite # required by the audit
  steps: []
`

func edited(t *testing.T, base, old, replacement string) string {
	t.Helper()
	if !strings.Contains(base, old) {
		t.Fatalf("fixture lacks %q", old)
	}
	return strings.Replace(base, old, replacement, 1)
}

func TestWorkflowAuditDigestIgnoresYAMLCommentChanges(t *testing.T) {
	t.Parallel()
	baseline := runAuditFixture(t, &auditFixtureServer{t: t, workflow: commentedWorkflowYAML, localAction: commentedActionYAML})
	tests := []struct {
		name     string
		workflow string
		action   string
	}{
		{"workflow full-line comment edited", edited(t, commentedWorkflowYAML, "The one publishing job.", "The only publishing job."), commentedActionYAML},
		{"workflow full-line comment added", edited(t, commentedWorkflowYAML, "permissions:\n", "# Least privilege.\npermissions:\n"), commentedActionYAML},
		{"workflow full-line comment removed", edited(t, commentedWorkflowYAML, "# Publishes releases.\n", ""), commentedActionYAML},
		{"workflow trailing comment edited", edited(t, commentedWorkflowYAML, "# shown in the Actions tab", "# the display name"), commentedActionYAML},
		{"workflow trailing comment added", edited(t, commentedWorkflowYAML, "contents: write\n", "contents: write   # pushes tags\n"), commentedActionYAML},
		{"workflow trailing comment removed", edited(t, commentedWorkflowYAML, " # pinned by tag", ""), commentedActionYAML},
		{"action full-line comment edited", commentedWorkflowYAML, edited(t, commentedActionYAML, "# Release helper.", "# Releases the build.")},
		{"action full-line comment added", commentedWorkflowYAML, edited(t, commentedActionYAML, "  steps: []\n", "  # No steps yet.\n  steps: []\n")},
		{"action full-line comment removed", commentedWorkflowYAML, edited(t, commentedActionYAML, "# Release helper.\n", "")},
		{"action trailing comment edited", commentedWorkflowYAML, edited(t, commentedActionYAML, "# display name", "# shown in logs")},
		{"action trailing comment added", commentedWorkflowYAML, edited(t, commentedActionYAML, "  steps: []\n", "  steps: [] # none\n")},
		{"action trailing comment removed", commentedWorkflowYAML, edited(t, commentedActionYAML, " # required by the audit", "")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			audit := runAuditFixture(t, &auditFixtureServer{t: t, workflow: tt.workflow, localAction: tt.action})
			if audit.WorkflowAuditDigest != baseline.WorkflowAuditDigest {
				t.Fatal("a change to YAML comments alone moved the workflow audit digest")
			}
		})
	}
}

func TestWorkflowAuditDigestCoversChangesTheCommentCheckCannotClear(t *testing.T) {
	t.Parallel()
	shellComment := edited(t, auditedWorkflowYAML, "      - run: echo \"${{ secrets.DEPLOY_KEY }}\"\n",
		"      - run: |\n          echo \"${{ secrets.DEPLOY_KEY }}\"\n          # shell note\n")
	tests := []struct {
		name          string
		before, after *auditFixtureServer
	}{
		{
			"hash line inside a run block",
			&auditFixtureServer{t: t, workflow: shellComment},
			&auditFixtureServer{t: t, workflow: edited(t, shellComment, "# shell note", "# other note")},
		},
		{
			"comment in an unparsable action file",
			&auditFixtureServer{t: t, localAction: "name: [release # one\n"},
			&auditFixtureServer{t: t, localAction: "name: [release # two\n"},
		},
		{
			"hash line in a non-YAML action file",
			&auditFixtureServer{t: t, actionScript: "#!/bin/sh\n# one\necho release\n"},
			&auditFixtureServer{t: t, actionScript: "#!/bin/sh\n# two\necho release\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if runAuditFixture(t, tt.before).WorkflowAuditDigest == runAuditFixture(t, tt.after).WorkflowAuditDigest {
				t.Fatal("a change the comment check cannot clear left the workflow audit digest unchanged")
			}
		})
	}
}

func TestWorkflowAuditOfCommentedFilesMatchesTheCommentFreeAudit(t *testing.T) {
	t.Parallel()
	commentFreeAction := "name: release\nruns:\n  using: composite\n  steps: []\n"
	commentFree := runAuditFixture(t, &auditFixtureServer{t: t, workflow: auditedWorkflowYAML, localAction: commentFreeAction})
	commented := runAuditFixture(t, &auditFixtureServer{t: t, workflow: commentedWorkflowYAML, localAction: commentedActionYAML})
	commentFree.AuditedAt, commented.AuditedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(commentFree, commented) {
		t.Fatalf("comments changed the audit:\ncomment-free %+v\ncommented    %+v", commentFree, commented)
	}
}
