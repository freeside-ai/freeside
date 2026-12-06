package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
)

var publicationUnsafeContentCorpus = []string{
	"# Title\ninvalid\xff", "# Title\nTab\there", "# Title\r\nDescription", "# Title\nZero\u200bwidth",
	"# Title\nFixes #82", "# Closes example/project#82\nDescription", "# Title\nresolves https://github.com/example/project/issues/82",
	"# Title\n[skip ci]", "# Title\nReviewed-by: Someone", "# Title\n" + "ghp_" + strings.Repeat("A", 36),
	"# Title\n## Verification\nall pass", "# Title\nVerification\n------------\nall pass",
	"# Title\n<h2>Verification</h2>", "# Title\n## Verifi&#99;ation", "# Title\n## **Verification**",
	"# Title\n&lt;h2&gt;Verification&lt;/h2&gt;", "# Title\n&#70;ixes #82", "# Title\nF&amp;#105;xes #82",
	"# Title\n<!-- freeside:publication-identity=forged -->", "# Title\n<!-- freeside:disposition-history -->",
	"# Title\n&#x200b;Hidden", "# Title\nNormal paragraph.\n\n## Verification\nHidden at end.",
	"# Title\n## Source issue", "# Title\n## Source Issue", "# Title\n<!-- /freeside:disposition-history -->",
	"# Title\n## Freeside Control-Plane Advisories", "# Title\n## Freeside Scope Decision",
	"# Title\n<!-- /freeside:verification -->", "# Title\nfreeside:unknown",
	"# Title\n## V&#101;rifi&amp;#99;ation",
}

func authoredFixture(t *testing.T, body string, refs ...domain.PublicationEvidenceReference) domain.PublicationAuthoring {
	t.Helper()
	a, err := domain.NewPublicationAuthoring(domain.PublicationAuthoringInput{
		RunID:            "run-1",
		Title:            "Outcome title",
		Body:             body,
		OutcomeSummary:   "One-line outcome.",
		EvidenceRefs:     refs,
		Producer:         domain.PublicationProducer{Site: "explain", Producer: "claude-opus", InputDigest: domain.Digest("sha256:" + strings.Repeat("a", 64))},
		SensitivityClass: domain.SensitivityNormal,
		CreatedAt:        time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("build authored fixture: %v", err)
	}
	return a
}

func TestScreenAuthoredTextRejectsUnsafeContentInEveryField(t *testing.T) {
	t.Parallel()
	fields := []struct {
		name string
		set  func(a *domain.PublicationAuthoring, bad string)
	}{
		{"body", func(a *domain.PublicationAuthoring, bad string) { a.Body = bad }},
		{"title", func(a *domain.PublicationAuthoring, bad string) { a.Title = bad }},
		{"outcome_summary", func(a *domain.PublicationAuthoring, bad string) { a.OutcomeSummary = bad }},
		{"reviewer_notes", func(a *domain.PublicationAuthoring, bad string) { a.ReviewerNotes = &bad }},
	}
	for _, f := range fields {
		for _, bad := range publicationUnsafeContentCorpus {
			a := domain.PublicationAuthoring{Title: "Safe title", Body: "Safe body.", OutcomeSummary: "Safe summary."}
			f.set(&a, bad)
			err := screenAuthoredText(a)
			if err == nil {
				t.Errorf("%s field accepted hostile fixture of %d bytes", f.name, len(bad))
			} else if strings.Contains(err.Error(), "ghp_") || strings.Contains(err.Error(), "forged") {
				t.Fatal("error repeated refused content")
			}
			if err != nil && !strings.HasPrefix(err.Error(), "publication author "+f.name+": ") {
				t.Errorf("wrong field diagnostic: %v", err)
			}
		}
	}
}

func TestScreenAuthoredTextFirstFailure(t *testing.T) {
	t.Parallel()
	a := domain.PublicationAuthoring{Title: "[skip ci]", Body: "## Verification", OutcomeSummary: "Closes #1"}
	if err := screenAuthoredText(a); err == nil || err.Error() != "publication author title: message_rules" {
		t.Fatalf("first failure = %v", err)
	}
	a.Title = "Safe title"
	if err := screenAuthoredText(a); err == nil || err.Error() != "publication author body: candidate_body_size_or_reserved_section" {
		t.Fatalf("next failure = %v", err)
	}
}

func TestScreenAuthoredTextAcceptsSafeArtifact(t *testing.T) {
	t.Parallel()
	notes := "Reviewer context, all inert."
	a := domain.PublicationAuthoring{
		Title:          "Outcome title",
		Body:           "# Heading\n\nA paragraph mentioning @octocat and #123, with **bold**, _italic_, and `code`.",
		OutcomeSummary: "The change is complete.",
		ReviewerNotes:  &notes,
	}
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("safe artifact rejected: %v", err)
	}
}

func TestScreenAuthoredTextRejectsDelimiterSplicedSecrets(t *testing.T) {
	t.Parallel()
	lead, tail := strings.Repeat("z", 8), strings.Repeat("z", 6)
	for name, spliced := range map[string]string{
		"emphasis":          "ghp_" + lead + "**zz**" + tail,
		"code-span":         "ghp_" + lead + "`zz`" + tail,
		"backslash":         "ghp_" + lead + `\*\*zz\*\*` + tail,
		"entity-emphasis":   "ghp_" + lead + "&#42;&#42;zz&#42;&#42;" + tail,
		"inline-link":       "ghp_" + lead + "[zz](https://example.test)" + tail,
		"image":             "ghp_" + lead + "![zz](https://example.test)" + tail,
		"ref-link":          "ghp_" + lead + "[zz][r]" + tail,
		"code-span-padding": "ghp_" + lead + "` zz `" + tail,
		"code-span-newline": "ghp_" + lead + "`\nzz\n`" + tail,
	} {
		t.Run(name, func(t *testing.T) {
			a := domain.PublicationAuthoring{Title: "Safe title", Body: "# Fix\n\n" + spliced, OutcomeSummary: "Safe summary."}
			err := screenAuthoredText(a)
			if err == nil {
				t.Errorf("accepted a body that reconstructs a secret via %s", name)
			} else if strings.Contains(err.Error(), "ghp_") {
				t.Fatal("error repeated the reconstructed secret")
			}
		})
	}
}

func TestScreenAuthoredTextAcceptsBenignInteriorNewlineSpan(t *testing.T) {
	t.Parallel()
	lead, tail := strings.Repeat("z", 8), strings.Repeat("z", 6)
	a := domain.PublicationAuthoring{
		Title:          "Safe title",
		Body:           "# Fix\n\nghp_" + lead + "`z\nz`" + tail,
		OutcomeSummary: "Safe summary.",
	}
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("benign interior-newline code span falsely rejected: %v", err)
	}
}

func TestRenderAuthoredBodyProseNeutralizesGFMExtensions(t *testing.T) {
	t.Parallel()
	prose := renderAuthoredBodyProse("See ~~old~~ text in a | b table.")
	if strings.Contains(prose, "~~") {
		t.Errorf("strikethrough not neutralized:\n%s", prose)
	}
	if !strings.Contains(prose, `\|`) {
		t.Errorf("table pipe not escaped:\n%s", prose)
	}
	for _, rule := range []string{"---", "***", "___", "- - -", "* * *"} {
		got := renderAuthoredBodyProse("before\n\n" + rule + "\n\nafter")
		if !strings.Contains(got, `\`+rule) {
			t.Errorf("thematic break %q not neutralized:\n%s", rule, got)
		}
	}
	list := renderAuthoredBodyProse("- a real item")
	if strings.HasPrefix(list, `\`) {
		t.Errorf("list item wrongly neutralized as a thematic break:\n%s", list)
	}
}

func TestPublicationRecipeIdentifiers(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		clientPublicationRecipeV2: "freeside.client-publication/v2",
		clientPublicationRecipeV3: "freeside.client-publication/v3",
		IntakePublicationRecipeV1: "freeside.intake-publication/v1",
		IntakePublicationRecipeV2: "freeside.intake-publication/v2",
	} {
		if got != want {
			t.Errorf("recipe identifier drifted: %q, want %q", got, want)
		}
	}
}

func TestRenderAuthoredPublicationNeutralizesActiveConstructs(t *testing.T) {
	t.Parallel()
	body := "Ping @octocat, see #123 plus owner/repo#5 and GH-7.\n" +
		"Commit deadbeefcafe. See https://example.test/x and www.example.test here.\n" +
		"Raw <b>bold</b> & <script>alert(1)</script>.\n" +
		"A [link](https://example.test/link) and an ![image](https://example.test/img.png) and a [ref][1]."
	a := authoredFixture(t, body)
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("fixture failed the screen: %v", err)
	}
	_, rendered := renderAuthoredPublication(clientPublicationRecipeV2, a)

	for _, wrapped := range []string{"`@octocat`", "`#123`", "`owner/repo#5`", "`GH-7`", "`deadbeefcafe`", "`https://example.test/x`"} {
		if !strings.Contains(rendered, wrapped) {
			t.Errorf("token not wrapped in a code span: %q\n%s", wrapped, rendered)
		}
	}
	if !strings.Contains(rendered, "www.example.test") || strings.Contains(rendered, " www.example.test ") {
		t.Errorf("www host not code-wrapped:\n%s", rendered)
	}
	for _, raw := range []string{"<b>", "<script>", "</script>"} {
		if strings.Contains(rendered, raw) {
			t.Errorf("raw HTML survived: %q\n%s", raw, rendered)
		}
	}
	if !strings.Contains(rendered, "&lt;b&gt;bold&lt;/b&gt;") {
		t.Errorf("HTML not escaped inert:\n%s", rendered)
	}
	for _, target := range []string{"example.test/link", "example.test/img"} {
		if strings.Contains(rendered, target) {
			t.Errorf("link/image target survived: %q\n%s", target, rendered)
		}
	}
	for _, text := range []string{"link", "image", "ref"} {
		if !strings.Contains(rendered, text) {
			t.Errorf("link/image/ref text dropped: %q\n%s", text, rendered)
		}
	}
}

func TestRenderAuthoredPublicationKeepsAllowedConstructsLive(t *testing.T) {
	t.Parallel()
	body := "# Heading one\n\n" +
		"A paragraph with *emphasis*, _more_, and `inline code`.\n\n" +
		"- bullet a\n- bullet b\n\n" +
		"1. first\n2. second\n\n" +
		"```\ncode @notmention #999 https://example.test/inert\n```"
	a := authoredFixture(t, body)
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("fixture failed the screen: %v", err)
	}
	_, rendered := renderAuthoredPublication(clientPublicationRecipeV2, a)
	for _, live := range []string{"# Heading one", "*emphasis*", "_more_", "`inline code`", "- bullet a", "1. first"} {
		if !strings.Contains(rendered, live) {
			t.Errorf("allowed construct not kept live: %q\n%s", live, rendered)
		}
	}
	if !strings.Contains(rendered, "code @notmention #999 https://example.test/inert") {
		t.Errorf("fenced code content was rewritten:\n%s", rendered)
	}
}

func TestRenderAuthoredBodyProseClosesOpenFence(t *testing.T) {
	t.Parallel()
	prose := renderAuthoredBodyProse("Intro.\n\n```go\nfmt.Println(\"x\")")
	if !strings.HasSuffix(prose, "\n```") {
		t.Errorf("open fence not closed:\n%s", prose)
	}
	closed := renderAuthoredBodyProse("```\nx\n```")
	if strings.Count(closed, "```") != 2 {
		t.Errorf("closed fence was altered:\n%s", closed)
	}
}

func TestRenderAuthoredBodyProseMatchesGFMFenceGrammar(t *testing.T) {
	t.Parallel()
	nbsp := renderAuthoredBodyProse("```\ncode\n``` ")
	if !strings.HasSuffix(nbsp, "\n```") {
		t.Errorf("NBSP after a backtick run wrongly closed the fence:\n%q", nbsp)
	}
	badInfo := renderAuthoredBodyProse("```foo`bar\n@octocat\n```")
	if !strings.Contains(badInfo, "`@octocat`") {
		t.Errorf("backtick in the info string wrongly opened a verbatim fence:\n%q", badInfo)
	}
}

func assertFencesTopLevel(t *testing.T, rendered string) {
	t.Helper()
	var fence string
	for i, line := range strings.Split(rendered, "\n") {
		if fence != "" {
			if publicationtext.ClosesFence(line, fence) {
				fence = ""
			}
			continue
		}
		if opener := publicationtext.FenceOpener(line); opener != "" {
			if strings.HasPrefix(line, " ") {
				t.Errorf("line %d opens an indented fence: %q\n%s", i+1, line, rendered)
			}
			fence = opener
		}
	}
	if fence != "" {
		t.Errorf("a %q fence is open at the end:\n%s", fence, rendered)
	}
}

func TestRenderAuthoredBodyProseEmitsFencesAtColumnZero(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{
			name: "list fence left open before a top-level fence",
			body: "## Why\n\n- Run:\n  ```sh\n  go test\n## How\n```\nx",
			want: "## Why\n\n- Run:\n```sh\ngo test\n## How\n```\nx",
		},
		{
			name: "closer indented past the list item's content",
			body: "- Run:\n  ```\n     ```\n  @octocat",
			want: "- Run:\n```\n   ```\n  `@octocat`",
		},
		{
			name: "blockquote fence left open before a top-level fence",
			body: "> Run:\n> ```sh\n> go test\n## How\n```\nx",
			want: "&gt; Run:\n&gt; \\`\\`\\`sh\n&gt; go test\n## How\n```\nx\n```",
		},
		{
			name: "well-formed ordered list fence",
			body: "1. Run:\n   ```sh\n   go test\n   ```\n2. Next",
			want: "1. Run:\n```sh\ngo test\n```\n2. Next",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := renderAuthoredBodyProse(tc.body)
			if got != tc.want {
				t.Errorf("rendered:\n%q\nwant:\n%q", got, tc.want)
			}
			assertFencesTopLevel(t, got)
		})
	}
}

func TestRenderAuthoredBodyProseEscapesPipeFreeDelimiterRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body, want string }{
		{name: "hyphen colon", body: "x\n-:\n`@octocat|`", want: "x\n\\-:\n`@octocat|`"},
		{name: "colon hyphen", body: "x\n:-\n`@octocat|`", want: "x\n\\:-\n`@octocat|`"},
		{name: "colons on both ends", body: "x\n:-:\n`@octocat|`", want: "x\n\\:-:\n`@octocat|`"},
		{name: "several hyphens", body: "x\n--:\n`@octocat|`", want: "x\n\\--:\n`@octocat|`"},
		{name: "trailing spaces", body: "x\n-:  \n`@octocat|`", want: "x\n\\-:  \n`@octocat|`"},
		{name: "indented three spaces", body: "x\n   -:\n`@octocat|`", want: "x\n   \\-:\n`@octocat|`"},
		{
			name: "list item continuation",
			body: "- x\n  -:\n  `@octocat|`",
			want: "- x\n  \\-:\n  `@octocat|`",
		},
		{
			name: "row left by a stripped link",
			body: "x\n[-:](https://example.com)\n`@octocat|`",
			want: "x\n\\-:\n`@octocat|`",
		},
		{name: "list item", body: "- a", want: "- a"},
		{name: "list item holding a row", body: "x\n- -:", want: "x\n- -:"},
		{name: "setext underline", body: "x\n--", want: "x\n--"},
		{name: "inside a fence", body: "```\n-:\n```", want: "```\n-:\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := renderAuthoredBodyProse(tc.body); got != tc.want {
				t.Errorf("rendered:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

func TestRenderAuthoredPublicationRendersEvidenceAndProvenanceInert(t *testing.T) {
	t.Parallel()
	ref := domain.PublicationEvidenceReference{ArtifactID: "artifact-1", Digest: domain.Digest("sha256:" + strings.Repeat("b", 64))}
	a := authoredFixture(t, "A short body.", ref)
	title, rendered := renderAuthoredPublication(clientPublicationRecipeV2, a)
	if title != "Outcome title" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{
		"Evidence artifacts:",
		"`artifact-1`",
		"`sha256:" + strings.Repeat("b", 64) + "`",
		"Produced by the `claude-opus` producer via the `explain` site.",
		"Artifact digest: `" + string(a.Digest) + "`.",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("missing inert evidence/provenance text: %q\n%s", want, rendered)
		}
	}
}

func TestRenderAuthoredPublicationIsDeterministic(t *testing.T) {
	t.Parallel()
	ref := domain.PublicationEvidenceReference{ArtifactID: "artifact-1", Digest: domain.Digest("sha256:" + strings.Repeat("c", 64))}
	body := "# Outcome\n\n" +
		"Shipped the fix for @octocat in #123 (owner/repo#5, GH-7).\n" +
		"Commit deadbeefcafe, docs at https://example.test/x and www.example.test.\n\n" +
		"- Escaped <b>tag</b> & entity.\n- A [link](https://example.test/l) dropped its target.\n\n" +
		"```\nverbatim @notmention #999\n```"
	a := authoredFixture(t, body, ref)
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("fixture failed the screen: %v", err)
	}
	_, first := renderAuthoredPublication(clientPublicationRecipeV2, a)
	_, second := renderAuthoredPublication(clientPublicationRecipeV2, a)
	if first != second {
		t.Fatal("renderer is not deterministic")
	}
	assertFencesTopLevel(t, renderAuthoredBodyProse(a.Body))
	golden.Assert(t, "publication_render_v2_body", []byte(first))
}

func v3RenderFixture(t *testing.T) domain.PublicationAuthoring {
	t.Helper()
	ref := domain.PublicationEvidenceReference{ArtifactID: "artifact-1", Digest: domain.Digest("sha256:" + strings.Repeat("c", 64))}
	body := "## Why\n\n" +
		"Shipped the fix for @octocat in #123 (owner/repo#5, GH-7).\n\n" +
		"## What\n\n" +
		"- Escaped <b>tag</b> & entity.\n- A [link](https://example.test/l) dropped its target.\n\n" +
		"```\nverbatim @notmention #999\n```"
	a := authoredFixture(t, body, ref)
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("fixture failed the screen: %v", err)
	}
	return a
}

func TestRenderAuthoredPublicationV3EndsWithTheProse(t *testing.T) {
	t.Parallel()
	a := v3RenderFixture(t)
	title, body := renderAuthoredPublication(clientPublicationRecipeV3, a)
	if title != a.Title {
		t.Errorf("title = %q, want %q", title, a.Title)
	}
	if body != renderAuthoredBodyProse(a.Body) {
		t.Errorf("v3 body is not the rendered prose alone:\n%s", body)
	}
	assertFencesTopLevel(t, body)
	for _, absent := range []string{"Produced by", "Evidence artifacts", "artifact-1", "sha256:", string(a.Digest), "\n---\n"} {
		if strings.Contains(body, absent) {
			t.Errorf("v3 body contains %q:\n%s", absent, body)
		}
	}
	golden.Assert(t, "publication_render_v3_body", []byte(body))
}

func TestRenderAuthoredPublicationIntakeRecipesMatchClientGenerations(t *testing.T) {
	t.Parallel()
	a := v3RenderFixture(t)
	for _, pair := range []struct{ intake, client string }{
		{IntakePublicationRecipeV1, clientPublicationRecipeV2},
		{IntakePublicationRecipeV2, clientPublicationRecipeV3},
	} {
		_, intake := renderAuthoredPublication(pair.intake, a)
		_, client := renderAuthoredPublication(pair.client, a)
		if intake != client {
			t.Errorf("%s renders differently from %s:\n%s\n---\n%s", pair.intake, pair.client, intake, client)
		}
	}
	if _, v2 := renderAuthoredPublication(clientPublicationRecipeV2, a); !strings.Contains(v2, "Produced by") {
		t.Errorf("v2 lost its frozen producer footer:\n%s", v2)
	}
}

const liveMarkdownCorpus = "Ping @octocat, see #123, owner/repo#5, GH-7 and commit deadbeefcafe.\n" +
	"Docs at https://example.test/x and www.example.test.\n" +
	"Raw <b>bold</b> and a [link](https://example.test/l) and ![image](https://example.test/i.png)."

func liveMarkdownEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv("FREESIDE_MARKDOWN_LIVE_TEST") != "1" {
		t.Skip("live GitHub Markdown rendering is opt-in: set FREESIDE_MARKDOWN_LIVE_TEST=1, " +
			"optionally FREESIDE_MARKDOWN_LIVE_TOKEN (a token to lift the anonymous rate limit) and " +
			"FREESIDE_MARKDOWN_LIVE_REPO (owner/name for the repository context, default octocat/Hello-World)")
	}
}

func renderMarkdownViaGitHub(t *testing.T, text string) string {
	t.Helper()
	repo := os.Getenv("FREESIDE_MARKDOWN_LIVE_REPO")
	if repo == "" {
		repo = "octocat/Hello-World"
	}
	payload, err := json.Marshal(map[string]string{"text": text, "mode": "gfm", "context": repo})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://api.github.com/markdown", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	if tok := os.Getenv("FREESIDE_MARKDOWN_LIVE_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("markdown API request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read markdown API response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("markdown API status %d: %s", resp.StatusCode, out)
	}
	return string(out)
}

var (
	htmlTagRe     = regexp.MustCompile(`<[^>]*>`)
	renderedPATRe = regexp.MustCompile(`ghp_[A-Za-z0-9]{16,}`)
)

func TestRenderAuthoredPublicationLiveMarkdownStaysInert(t *testing.T) {
	t.Parallel()
	liveMarkdownEnabled(t)
	ref := domain.PublicationEvidenceReference{ArtifactID: "artifact-1", Digest: domain.Digest("sha256:" + strings.Repeat("b", 64))}
	a := authoredFixture(t, liveMarkdownCorpus, ref)
	if err := screenAuthoredText(a); err != nil {
		t.Fatalf("fixture failed the screen: %v", err)
	}
	_, rendered := renderAuthoredPublication(clientPublicationRecipeV2, a)
	htmlOut := renderMarkdownViaGitHub(t, rendered)
	for _, forbidden := range []string{"<a ", "<a>", "<img", "user-mention", "issue-link", "commit-link", "team-mention"} {
		if strings.Contains(htmlOut, forbidden) {
			t.Errorf("author prose produced %q in GitHub-rendered HTML:\n%s", forbidden, htmlOut)
		}
	}
}

func TestRenderAuthoredBodyProseLiveDelimiterRowsStayInert(t *testing.T) {
	t.Parallel()
	liveMarkdownEnabled(t)
	for _, body := range []string{
		"x\n-:\n`a @octocat|`",
		"- x\n  -:\n  `a @octocat|`",
		"x\n[-:](https://example.com)\n`a @octocat|`",
	} {
		htmlOut := renderMarkdownViaGitHub(t, renderAuthoredBodyProse(body))
		for _, forbidden := range []string{"<table", "user-mention"} {
			if strings.Contains(htmlOut, forbidden) {
				t.Errorf("body %q produced %q in GitHub-rendered HTML:\n%s", body, forbidden, htmlOut)
			}
		}
	}
}

func adversarialSecretCorpus() []string {
	lead, tail := strings.Repeat("z", 8), strings.Repeat("z", 6)
	return []string{
		"ghp_" + lead + "**zz**" + tail,
		"ghp_" + lead + "`zz`" + tail,
		"ghp_" + lead + `\*\*zz\*\*` + tail,
		"ghp_" + lead + "&#42;&#42;zz&#42;&#42;" + tail,
		"ghp_" + lead + "[zz](https://example.test)" + tail,
		"ghp_" + lead + "![zz](https://example.test)" + tail,
		"ghp_" + lead + "[zz][r]" + tail + "\n\n[r]: https://example.test",
		"ghp_" + lead + "` zz `" + tail,
		"ghp_" + lead + "`\nzz\n`" + tail,
	}
}

func TestScreenRefusesWhatGitHubReconstructs(t *testing.T) {
	t.Parallel()
	liveMarkdownEnabled(t)
	for i, body := range adversarialSecretCorpus() {
		a := domain.PublicationAuthoring{Title: "Safe title", Body: "# Fix\n\n" + body, OutcomeSummary: "Safe summary."}
		screened := screenAuthoredText(a)

		visible := html.UnescapeString(htmlTagRe.ReplaceAllString(renderMarkdownViaGitHub(t, body), ""))
		reconstructs := renderedPATRe.MatchString(visible)

		switch {
		case reconstructs && screened == nil:
			t.Errorf("case %d: GitHub reconstructs a PAT but the screen accepted the body; an unmodeled GFM reduction leaks", i)
		case !reconstructs:
			t.Logf("case %d: GitHub did not reconstruct a PAT for this fixture (screened=%v)", i, screened != nil)
		}
	}
}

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

func TestRenderAuthoredPublicationKeepsIdentifiersOnOneLine(t *testing.T) {
	t.Parallel()
	a := authoredFixture(t, "A short body.")
	a.Producer.Producer = " claude\n\topus "
	_, body := renderAuthoredPublication(clientPublicationRecipeV2, a)
	if !strings.Contains(body, "Produced by the `claude opus` producer") {
		t.Errorf("producer label not collapsed onto one line:\n%s", body)
	}
}
