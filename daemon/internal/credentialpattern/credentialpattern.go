package credentialpattern

import "regexp"

type Rule struct {
	ID      string
	Name    string
	Pattern *regexp.Regexp
}

var rules = []Rule{
	{"anthropic_token", "an Anthropic key or token", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`)},
	{"github_token", "a GitHub token", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}`)},
	{"github_pat", "a GitHub token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
	{"aws_access_key_id", "an AWS access key id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"slack_token", "a Slack token", regexp.MustCompile(`\bxox[abprs]-[0-9A-Za-z-]{10,}\b`)},
	{"pem_private_key", "a PEM private key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
	{"gcp_service_account_key", "a GCP service-account key id", regexp.MustCompile(`"private_key_id"\s*:\s*"[0-9a-f]{40}"`)},
	{"google_oauth_access_token", "a Google OAuth access token", regexp.MustCompile(`ya29\.[0-9A-Za-z_.-]{20,}`)},
	{"google_oauth_refresh_token", "a Google OAuth refresh token", regexp.MustCompile(`1//[0-9A-Za-z_-]{40,}(?:[^0-9A-Za-z_+/=-]|$)`)},
	{"openai_api_key", "an OpenAI API key", regexp.MustCompile(`(?:\b|\\[bfnrt])sk-(?:proj|svcacct|admin|None)-[A-Za-z0-9_-]{40,}|(?:\b|\\[bfnrt])sk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}\b`)},
	{"openai_oauth_token", "an OpenAI sign-in token", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJodHRwczovL2FwaS5vcGVuYWkuY29t[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}`)},
	{"openai_oauth_refresh_token", "an OpenAI refresh token", regexp.MustCompile(`(?:\b|\\[bfnrt])rt\.[0-9]{1,4}\.[A-Za-z0-9_-]{40,}`)},
}

func All() []Rule {
	return append([]Rule(nil), rules...)
}

func Match(b []byte) bool {
	for _, rule := range rules {
		if rule.Pattern.Match(b) {
			return true
		}
	}
	return false
}
