package credentialpattern

import "regexp"

// Rule is one credential class.
type Rule struct {
	// ID names the class in import findings, for example "github_token".
	// It is persisted in findings, so it never changes once shipped.
	ID string
	// Name describes the class to an operator without echoing a match, for
	// example "a GitHub token". The export scan's refusal message carries it.
	Name string
	// Pattern matches the token's own structure.
	Pattern *regexp.Regexp
}

// rules are compiled once. The order is the importer's historical order;
// the export scan reports the first rule that matches, so the order only
// chooses which Name a refusal carries when one chunk holds two classes.
var rules = []Rule{
	{"anthropic_token", "an Anthropic key or token", regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{16,}`)},
	// Personal, OAuth, user-to-server, server-to-server, and refresh tokens.
	// No word boundaries: a token glued to a preceding word character
	// (GH_TOKEN_ghp_...) or followed by an underscore is still a token.
	{"github_token", "a GitHub token", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{16,}`)},
	// Fine-grained personal access tokens.
	{"github_pat", "a GitHub token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
	{"aws_access_key_id", "an AWS access key id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	// App, bot, user, refresh, and service tokens.
	{"slack_token", "a Slack token", regexp.MustCompile(`\bxox[abprs]-[0-9A-Za-z-]{10,}\b`)},
	// PEM private keys of any flavour.
	{"pem_private_key", "a PEM private key", regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
	{"gcp_service_account_key", "a GCP service-account key id", regexp.MustCompile(`"private_key_id"\s*:\s*"[0-9a-f]{40}"`)},
	// Google OAuth tokens. Google publishes no format and treats both as
	// opaque, so each rule keys on the form Google's own sample responses
	// show. Neither has a leading boundary, so a token glued to a word
	// character still matches.
	//
	// Access tokens: the sample responses in the DPoP adoption guide,
	// developers.google.com/identity/protocols/oauth2/resources/dpop-adoption.
	{"google_oauth_access_token", "a Google OAuth access token", regexp.MustCompile(`ya29\.[0-9A-Za-z_.-]{20,}`)},
	// Refresh tokens: the sample response in "Using OAuth 2.0 for Web Server
	// Applications", developers.google.com/identity/protocols/oauth2/web-server.
	// Standard base64 contains a "1//" run too, so the token must end at a
	// character outside the standard base64 alphabet, or at the end of the
	// scanned text: a base64 run goes on with "+", "/", or "=".
	{"google_oauth_refresh_token", "a Google OAuth refresh token", regexp.MustCompile(`1//[0-9A-Za-z_-]{40,}(?:[^0-9A-Za-z_+/=-]|$)`)},
}

// All returns every rule. The slice is a copy, so a caller can't add, drop,
// or reorder the rules another scanner reads; the compiled patterns are
// shared and safe for concurrent use.
func All() []Rule {
	return append([]Rule(nil), rules...)
}

// Match reports whether any rule matches b, and nothing else about the
// match: a caller that only needs to withhold content gets no rule, offset,
// or matched text it could echo into a log or a response. The live view of
// a running writer (internal/exec/stage) screens each pulled byte range with
// it, so that view and the export scan apply one rule set.
func Match(b []byte) bool {
	for _, rule := range rules {
		if rule.Pattern.Match(b) {
			return true
		}
	}
	return false
}
