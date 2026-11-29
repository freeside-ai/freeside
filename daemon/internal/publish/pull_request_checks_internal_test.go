package publish

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPullRequestChecksReadsEachSource: each trigger and each required check
// that counts as CI answers true alone, and what a pull request never starts
// answers false.
func TestPullRequestChecksReadsEachSource(t *testing.T) {
	t.Parallel()
	decoded := func(body string) any {
		var value any
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	tests := []struct {
		name       string
		on         string
		inactive   bool
		protection any
		rulesets   any
		want       bool
	}{
		{name: "nothing"},
		{name: "protection and rulesets the plan lacks", protection: auditUnavailableFeature{PlanUnavailable: true}, rulesets: auditUnavailableFeature{PlanUnavailable: true}},
		{name: "pull_request", on: "pull_request", want: true},
		{name: "pull_request beside unavailable protection", on: "pull_request", protection: auditUnavailableFeature{PlanUnavailable: true}, want: true},
		{name: "pull_request_target in a list", on: "[workflow_dispatch, pull_request_target]", want: true},
		{name: "inactive pull_request", on: "pull_request", inactive: true},
		{name: "schedule", on: "{schedule: [{cron: '0 0 * * *'}]}"},
		{name: "push", on: "push", want: true},
		{name: "push with no settings", on: "{push: }", want: true},
		{name: "push with a path filter", on: "{push: {paths: ['**.go']}}", want: true},
		{name: "push to named branches", on: "{push: {branches: [main, develop]}}"},
		{name: "push to branches a pattern names", on: "{push: {branches: [main, 'feat/*']}}", want: true},
		{name: "push to one pattern", on: "{push: {branches: '[a-z]+'}}", want: true},
		{name: "push to named branches with a pattern excluded", on: "{push: {branches: [main, '!release/**']}}"},
		{name: "push to one branch", on: "{push: {branches: main}}"},
		{name: "push to every branch", on: "{push: {branches: ['**', '!gh-pages']}}", want: true},
		{name: "push to all but one branch", on: "{push: {branches-ignore: [gh-pages], tags: ['v*']}}", want: true},
		{name: "push of tags", on: "{push: {tags: ['v*']}}"},
		{name: "push of all but some tags", on: "{push: {tags-ignore: ['v0*']}}"},
		{name: "push to branches an anchor names", on: "{workflow_call: {x: &b [main]}, push: {branches: *b}}"},
		{name: "protection contexts", protection: decoded(`{"required_status_checks":{"contexts":["ci"]}}`), want: true},
		{name: "protection checks", protection: decoded(`{"required_status_checks":{"contexts":[],"checks":[{"context":"ci"}]}}`), want: true},
		{name: "protection with no check named", protection: decoded(`{"required_status_checks":{"contexts":[],"checks":[]}}`)},
		{name: "protection of reviews only", protection: decoded(`{"required_pull_request_reviews":{}}`)},
		{name: "ruleset check", rulesets: decoded(`[{"enforcement":"active","rules":[{"type":"deletion"}]},{"enforcement":"active","rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci"}]}}]}]`), want: true},
		{name: "ruleset workflow", rulesets: decoded(`[{"enforcement":"active","rules":[{"type":"workflows","parameters":{"workflows":[{"path":"ci.yml"}]}}]}]`), want: true},
		{name: "ruleset not enforced", rulesets: decoded(`[{"enforcement":"disabled","rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci"}]}}]}]`)},
		{name: "ruleset with no check named", rulesets: decoded(`[{"enforcement":"active","rules":[{"type":"required_status_checks","parameters":{"required_status_checks":[]}}]}]`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var sources []workflowSource
			if tt.on != "" {
				sources = []workflowSource{{
					Path: ".github/workflows/ci.yml", Active: !tt.inactive,
					Content: []byte("on: " + tt.on + "\njobs: {}\n"),
				}}
			}
			got, err := pullRequestChecks(sources, tt.protection, tt.rulesets)
			if err != nil || got != tt.want {
				t.Fatalf("pullRequestChecks = %t, %v; want %t", got, err, tt.want)
			}
		})
	}
}

// TestPullRequestContentSaysWhenNoCIWasFound: the line appears only when the
// audit read the repository's CI and found none, between the commands and the
// review, and never gives a body a Verification section of its own.
func TestPullRequestContentSaysWhenNoCIWasFound(t *testing.T) {
	t.Parallel()
	c, _ := verificationFixture(t)
	c.Title, c.Body = "Change", "Prose."
	identity := Identity{}
	compose := func(c Candidate, checks *bool) string {
		t.Helper()
		_, body, err := desiredPRContent(identity, c, closureResolution{}, checks)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	found, none := true, false
	for name, checks := range map[string]*bool{"not read": nil, "found": &found} {
		if body := compose(c, checks); strings.Contains(body, verificationNoCILine) {
			t.Errorf("CI %s: body says none was found:\n%s", name, body)
		}
	}
	body := compose(c, &none)
	if strings.Count(body, verificationNoCILine) != 1 || body != compose(c, &none) {
		t.Fatalf("body does not say once, and the same way again, that no CI was found:\n%s", body)
	}
	if bare := compose(Candidate{Title: "Change", Body: "Prose."}, &none); strings.Contains(bare, verificationHeading) {
		t.Errorf("a body with nothing to verify gained a section:\n%s", bare)
	}

	history := cleanDispositionHistory(t, c.HeadSHA)
	rep, _, err := candidateVerificationReport(c)
	if err != nil {
		t.Fatal(err)
	}
	section, err := renderVerification(&rep, &history, true)
	if err != nil {
		t.Fatal(err)
	}
	command := strings.LastIndex(section, "run by Freeside at")
	line := strings.Index(section, verificationNoCILine)
	review := strings.Index(section, "independent review")
	if command < 0 || line < command || review < line {
		t.Errorf("line is not between the commands and the review:\n%s", section)
	}
}
