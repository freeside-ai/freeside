package publicationtext

import "testing"

func TestFenceOpenerFollowsTheGFMDelimiterGrammar(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		"```":         "```",
		"   ```go":    "```",
		"    ```":     "",
		"``":          "",
		"~~~~":        "~~~~",
		"~~~ a`b":     "~~~",
		"``` a`b":     "",
		"```` info  ": "````",
	} {
		if got := FenceOpener(line); got != want {
			t.Errorf("FenceOpener(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestClosesFenceNeedsTheSameCharacterAtLeastAsLongWithOnlySpacesAndTabsAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line, opener string
		want         bool
	}{
		{"```", "```", true},
		{"`````", "```", true},
		{"```  \t", "```", true},
		{"``", "```", false},
		{"```", "````", false},
		{"~~~", "```", false},
		{"``` x", "```", false},
		{"``` ", "```", false},
		{"not a fence", "```", false},
	} {
		if got := ClosesFence(tc.line, tc.opener); got != tc.want {
			t.Errorf("ClosesFence(%q, %q) = %v, want %v", tc.line, tc.opener, got, tc.want)
		}
	}
}

func TestClosingFenceMatchesTheOpenersCharacterAndLength(t *testing.T) {
	t.Parallel()
	for opener, want := range map[string]string{"```": "```", "~~~~~": "~~~~~"} {
		if got := ClosingFence(opener); got != want || !ClosesFence(got, opener) {
			t.Errorf("ClosingFence(%q) = %q, want %q", opener, got, want)
		}
	}
}
