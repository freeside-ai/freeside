package engine

import (
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestOnlyAuthoredRecipesRunTheAuthorAndOnlyIntakeRecipesKeepTheLiteralFallback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		recipe           string
		authored, intake bool
	}{
		{clientPublicationRecipeV1, false, false},
		{"", false, false},
		{clientPublicationRecipeV2, true, false},
		{clientPublicationRecipeV3, true, false},
		{IntakePublicationRecipeV1, true, true},
		{IntakePublicationRecipeV2, true, true},
	} {
		if authoredPublicationRecipe(tc.recipe) != tc.authored || intakePublicationRecipe(tc.recipe) != tc.intake {
			t.Errorf("recipe %q: authored %v, intake %v; want %v, %v", tc.recipe,
				authoredPublicationRecipe(tc.recipe), intakePublicationRecipe(tc.recipe), tc.authored, tc.intake)
		}
	}
}

func TestScreenAuthoredTextHoldsEachFieldToItsOwnBound(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", domain.MaxPublicationAuthoringTitleBytes+1)
	if err := screenAuthoredText(domain.PublicationAuthoring{Title: long, Body: "Body.", OutcomeSummary: "Summary."}); err == nil {
		t.Error("a title past its bound was accepted")
	}
	if err := screenAuthoredText(domain.PublicationAuthoring{Title: "Title", Body: long, OutcomeSummary: "Summary."}); err != nil {
		t.Errorf("a body within its own bound was refused: %v", err)
	}
}

func TestRenderAuthoredBodyProseKeepsANestedListItemsIndentation(t *testing.T) {
	t.Parallel()
	body := "- outer\n  - nested\n   1. deeper"
	if got := renderAuthoredBodyProse(body); got != body {
		t.Errorf("rendered:\n%q\nwant:\n%q", got, body)
	}
}

func TestThematicBreakNeedsThreeOfOneMarker(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]bool{
		"- - -":    true,
		" ***\t":   true,
		"_ _ _ _":  true,
		"--":       false,
		"- * -":    false,
		"-_-":      false,
		"- item":   false,
		"--- text": false,
	} {
		if got := isThematicBreak(line); got != want {
			t.Errorf("isThematicBreak(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestRenderAuthoredBodyProseEscapesAnUnterminatedBacktickRun(t *testing.T) {
	t.Parallel()
	if got, want := renderAuthoredBodyProse("a ` @octocat"), "a \\` `@octocat`"; got != want {
		t.Errorf("rendered %q, want %q", got, want)
	}
}

func TestAutolinkTokensStopAtALessThanSign(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"https://example.test/a<b>": "`https://example.test/a`&lt;b&gt;",
		"www.example.test<i>":       "`www.example.test`&lt;i&gt;",
	} {
		if got := neutralizePlainText(text); got != want {
			t.Errorf("neutralizePlainText(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestEscapeInertTextEscapesTheBackslashBeforeAddingEscapes(t *testing.T) {
	t.Parallel()
	if got, want := escapeInertText("\\[x]`~|"), "\\\\\\[x\\]\\`\\~\\|"; got != want {
		t.Errorf("escapeInertText = %q, want %q", got, want)
	}
}

func TestCodeSpanOutrunsInnerBackticksAndPadsAnEdgeBacktick(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]string{
		"x":    "`x`",
		"a``b": "```a``b```",
		"`x":   "`` `x ``",
		"x`":   "`` x` ``",
	} {
		if got := codeSpan(s); got != want {
			t.Errorf("codeSpan(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestRenderAuthoredPublicationKeepsIdentifiersOnOneLine(t *testing.T) {
	t.Parallel()
	a := authoredFixture(t, "A short body.")
	a.Producer.Producer = " claude\n\topus "
	_, body := renderAuthoredPublication(clientPublicationRecipeV2, a)
	if !strings.Contains(body, "Produced by the `claude opus` producer") {
		t.Errorf("producer label not collapsed onto one line:\n%s", body)
	}
}
