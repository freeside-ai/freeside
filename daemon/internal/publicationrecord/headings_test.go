package publicationrecord

import "testing"

func TestContainsVerificationHeadingReadsTheVisibleTitle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{"atx", "## Verification", true},
		{"atx closing hashes", "## Verification ##", true},
		{"setext", "Verification\n---", true},
		{"html heading", "<h2 class=\"x\">Verification</h2>", true},
		{"inside a list and a quote", "> - ## Verification", true},
		{"inline link keeps its label", "## [Verification](https://example.test/a_(b))", true},
		{"reference link keeps its label", "## [Verification][ref]", true},
		{"unbalanced emphasis", "## **Verif*ication", true},
		{"entity is visible text", "## Verific&#97;tion", true},
		{"invisible format character", "## Verifi\u200bcation", true},
		{"variation selector", "## Verification\ufe0f", true},
		{"distinct visible title", "## Verification plan", false},
		{"link destination is not visible", "## [Checks](https://example.test/Verification)", false},
		{"commented out heading", "<!-- ## Verification -->", false},
		{"plain paragraph", "Verification", false},
	} {
		if got := ContainsVerificationHeading(tc.body); got != tc.want {
			t.Errorf("%s: ContainsVerificationHeading(%q) = %v, want %v", tc.name, tc.body, got, tc.want)
		}
	}
}
