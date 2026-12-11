package credentialpattern_test

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
)

var ruleCases = map[string]struct {
	match   []string
	noMatch []string
}{
	"anthropic_token": {
		match: []string{
			"sk-ant-api03-" + strings.Repeat("A", 40),
			"prefixsk-ant-oat01-" + strings.Repeat("C", 40),
		},
		noMatch: []string{"sk-ant-oat01-...", "sk_ant_oat01_" + strings.Repeat("C", 40)},
	},
	"github_token": {
		match: []string{
			"ghp_" + strings.Repeat("A", 36),
			"GH_TOKEN_ghp_" + strings.Repeat("A", 36),
			"ghs_" + strings.Repeat("B", 36) + "_x",
			"gho_" + strings.Repeat("C", 16),
		},
		noMatch: []string{"ghp_" + strings.Repeat("D", 15), "ghp_", "ghx_" + strings.Repeat("E", 36)},
	},
	"github_pat": {
		match:   []string{"github_pat_" + strings.Repeat("B", 30)},
		noMatch: []string{"github_pat_" + strings.Repeat("B", 21), "xgithub_pat_" + strings.Repeat("B", 30)},
	},
	"aws_access_key_id": {
		match:   []string{"AKIA" + strings.Repeat("Q", 16), "ASIA" + strings.Repeat("7", 16)},
		noMatch: []string{"AKIA" + strings.Repeat("Q", 15), "AKIA" + strings.Repeat("Q", 17)},
	},
	"slack_token": {
		match:   []string{"xoxb-" + strings.Repeat("1", 20)},
		noMatch: []string{"xoxb-123", "xoxz-" + strings.Repeat("1", 20)},
	},
	"pem_private_key": {
		match:   []string{"-----BEGIN " + "OPENSSH PRIVATE KEY-----", "-----BEGIN " + "PRIVATE KEY-----"},
		noMatch: []string{"-----BEGIN PUBLIC KEY-----", "BEGIN PRIVATE KEY"},
	},
	"gcp_service_account_key": {
		match:   []string{`"private_key_id": "` + strings.Repeat("a", 40) + `"`},
		noMatch: []string{`"private_key_id": "` + strings.Repeat("a", 39) + `"`, `private_key_id = "abc"`},
	},
	"google_oauth_access_token": {
		match: []string{
			"ya29." + strings.Repeat("A", 40),
			"ya29." + strings.Repeat("a", 20),
			"prefixya29." + strings.Repeat("A", 40),
		},
		noMatch: []string{"ya29.", "ya29." + strings.Repeat("A", 19), "ya29-" + strings.Repeat("A", 40)},
	},
	"google_oauth_refresh_token": {
		match: []string{
			"1//" + "0" + strings.Repeat("B", 60),
			"1//" + strings.Repeat("B", 40),
			"token1//" + "0" + strings.Repeat("B", 60),
			"1//" + "0" + strings.Repeat("B", 60) + `"`,
			"1//" + "0" + strings.Repeat("B", 60) + "\n",
		},
		noMatch: []string{
			"1//" + strings.Repeat("C", 40) + "/x",
			"1//" + strings.Repeat("C", 40) + "+x",
			"1//" + strings.Repeat("C", 40) + "=",
			"1//" + strings.Repeat("C", 39),
			"total1//2",
		},
	},
	"openai_api_key": {
		match: []string{
			"sk-proj-" + strings.Repeat("A", 60),
			"sk-svcacct-" + strings.Repeat("B", 60),
			"sk-admin-" + strings.Repeat("C", 60),
			"sk-None-" + strings.Repeat("D", 60),
			"sk-" + strings.Repeat("a", 20) + "T3Blbk" + "FJ" + strings.Repeat("b", 20),
			"OPENAI_API_KEY=" + "sk-proj-" + strings.Repeat("A", 60),
			`"sk-proj-` + strings.Repeat("A", 60) + `"`,
			"\\n" + "sk-proj-" + strings.Repeat("A", 60),
			"\\t" + "sk-proj-" + strings.Repeat("A", 60),
			"\\n" + "sk-" + strings.Repeat("a", 20) + "T3Blbk" + "FJ" + strings.Repeat("b", 20),
		},
		noMatch: []string{
			"sk-proj-" + strings.Repeat("A", 39),
			"task-proj-" + strings.Repeat("A", 60),
			"risk-proj-" + strings.Repeat("A", 60),
			"sk-" + strings.Repeat("a", 48),
			"sk-" + strings.Repeat("a", 19) + "T3Blbk" + "FJ" + strings.Repeat("b", 20),
			"sk_live_" + strings.Repeat("A", 40),
		},
	},
	"openai_oauth_token": {
		match: []string{
			"eyJhbGciOiJSUzI1NiIs" + strings.Repeat("A", 20) + "." + "eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 40) + "." + strings.Repeat("C", 40),
		},
		noMatch: []string{
			"eyJhbGciOiJSUzI1NiIs" + strings.Repeat("A", 20) + "." + "eyJzdWIiOi" + strings.Repeat("B", 40) + "." + strings.Repeat("C", 40),
			"eyJhbGciOiJSUzI1NiIs" + strings.Repeat("A", 20) + "." + "eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 40),
			"eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 40),
			"eyJhbGciOiJSUzI1NiIs" + strings.Repeat("A", 20) + "." + "eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 40) + "." + strings.Repeat("C", 19),
			"eyJ" + strings.Repeat("A", 9) + "." + "eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 40) + "." + strings.Repeat("C", 40),
			"eyJhbGciOiJSUzI1NiIs" + strings.Repeat("A", 20) + "." + "eyJodHRwczovL2Fwa" + "S5vcGVuYWkuY29t" + strings.Repeat("B", 19) + "." + strings.Repeat("C", 40),
		},
	},
	"openai_oauth_refresh_token": {
		match: []string{
			"rt." + "1." + strings.Repeat("D", 60),
			`"rt.` + `1.` + strings.Repeat("D", 60) + `"`,
			"\\n" + "rt." + "1." + strings.Repeat("D", 60),
			"\\t" + "rt." + "1." + strings.Repeat("D", 60),
		},
		noMatch: []string{
			"rt." + "1." + strings.Repeat("D", 39),
			"part." + "1." + strings.Repeat("D", 60),
			"rt.x." + strings.Repeat("D", 60),
		},
	},
}

func TestRules(t *testing.T) {
	t.Parallel()
	all := credentialpattern.All()
	for _, rule := range all {
		cases := ruleCases[rule.ID]
		t.Run(rule.ID, func(t *testing.T) {
			t.Parallel()
			for _, s := range cases.match {
				if !rule.Pattern.MatchString(s) {
					t.Errorf("rule %s must match %q", rule.ID, s)
				}
				for _, other := range all {
					if other.ID != rule.ID && other.Pattern.MatchString(s) {
						t.Errorf("rule %s case %q must not match %s", rule.ID, s, other.ID)
					}
				}
			}
			for _, s := range cases.noMatch {
				if rule.Pattern.MatchString(s) {
					t.Errorf("rule %s must not match %q", rule.ID, s)
				}
			}
		})
	}
}

func TestEveryRuleHasCases(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	for _, rule := range credentialpattern.All() {
		if seen[rule.ID] {
			t.Errorf("duplicate rule id %q", rule.ID)
		}
		seen[rule.ID] = true
		if rule.Name == "" {
			t.Errorf("rule %q has no name", rule.ID)
		}
		cases, ok := ruleCases[rule.ID]
		if !ok || len(cases.match) == 0 || len(cases.noMatch) == 0 {
			t.Errorf("rule %q needs at least one matching and one non-matching case", rule.ID)
		}
	}
	for id := range ruleCases {
		if !seen[id] {
			t.Errorf("cases name rule %q, which does not exist", id)
		}
	}
}

func TestRuleNames(t *testing.T) {
	t.Parallel()
	want := map[string]string{ //nolint:gosec // G101: rule ids and refusal names, not credentials
		"anthropic_token":            "an Anthropic key or token",
		"github_token":               "a GitHub token",
		"github_pat":                 "a GitHub token",
		"aws_access_key_id":          "an AWS access key id",
		"slack_token":                "a Slack token",
		"pem_private_key":            "a PEM private key",
		"gcp_service_account_key":    "a GCP service-account key id",
		"google_oauth_access_token":  "a Google OAuth access token",
		"google_oauth_refresh_token": "a Google OAuth refresh token",
		"openai_api_key":             "an OpenAI API key",
		"openai_oauth_token":         "an OpenAI sign-in token",
		"openai_oauth_refresh_token": "an OpenAI refresh token",
	}
	got := make(map[string]string)
	for _, rule := range credentialpattern.All() {
		got[rule.ID] = rule.Name
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rules, want %d", len(got), len(want))
	}
	for id, name := range want {
		if got[id] != name {
			t.Errorf("rule %s name = %q, want %q", id, got[id], name)
		}
	}
}

func TestAllReturnsACopy(t *testing.T) {
	t.Parallel()
	first := credentialpattern.All()
	first[0] = credentialpattern.Rule{}
	if credentialpattern.All()[0].ID == "" {
		t.Fatal("editing All's result changed the shared list")
	}
}

func TestMatchCoversEveryRule(t *testing.T) {
	t.Parallel()
	for id, cases := range ruleCases {
		for _, s := range cases.match {
			if !credentialpattern.Match([]byte(`{"text":"` + s + `"}`)) {
				t.Errorf("Match missed rule %s case %q", id, s)
			}
		}
		for _, s := range cases.noMatch {
			if credentialpattern.Match([]byte(s)) {
				t.Errorf("Match flagged rule %s non-matching case %q", id, s)
			}
		}
	}
}
