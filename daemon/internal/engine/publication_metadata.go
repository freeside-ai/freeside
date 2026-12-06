package engine

import (
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/export"
	"github.com/freeside-ai/freeside/daemon/internal/importer"
	"github.com/freeside-ai/freeside/daemon/internal/publicationtext"
	"github.com/freeside-ai/freeside/daemon/internal/publish"
)

const (
	clientPublicationRecipeV1 = "freeside.client-publication/v1"
	maxPublicMetadataBytes    = 8 << 10
	promptPlaceholderTitle    = "Outcome title"
)

var sourceIssueURL = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_.-]+/issues/[1-9][0-9]*$`)

func (w *productionPublicationWorkflow) holdPublicMetadataTask(ctx context.Context, task productionPublicationTask, imported importer.Result, err error) (productionTaskOutcome, error) {
	const recovery = " This candidate's imported metadata cannot be replaced. Send the paired client's stop_task command to POST /commands with this task's task/project IDs, current task snapshot version and sync epoch; wait for cancellation=confirmed. If needed, admit an updated producer prompt package containing the public-output instructions. Then submit the request as a new task with a new command ID. Any existing PR remains unchanged: inspect and disposition it before submitting replacement work."
	return w.holdBlockedTask(ctx, task, imported, err.Error()+recovery, domain.HoldTrustBlocked)
}

func canonicalSourceIssue(source string) string {
	if len(source) > 2048 || !sourceIssueURL.MatchString(source) ||
		strings.Contains(source, "/./") || strings.Contains(source, "/../") {
		return ""
	}
	return source
}

func TaskSourceIssue(source []byte) string {
	return canonicalSourceIssue(strings.TrimSpace(string(source)))
}

func publicationMetadata(p ProductionPublication, producer domain.InvocationID, claims []domain.AgentClaim) (string, string, error) {
	if err := p.Validate(); err != nil {
		return "", "", errors.New("publication metadata has invalid immutable recipe inputs")
	}
	if p.Recipe == "" || intakePublicationRecipe(p.Recipe) {
		return p.Title, p.Body, nil
	}
	var selected *domain.AgentClaim
	for i := range claims {
		if claims[i].Label != export.PublicationEvidenceLabel {
			continue
		}
		if selected != nil {
			return "", "", errors.New("publication metadata contains duplicate public claims; exactly one whole-change publication.md file is required")
		}
		selected = &claims[i]
	}
	if selected == nil {
		return "", "", errors.New("publication requires public metadata from .freeside-evidence/publication.md; private summaries cannot be used")
	}
	c := *selected
	if c.Validate() != nil || c.Text == nil || c.Text.MediaType != domain.MediaTypeTextMarkdown ||
		c.Provenance.ProducerClass != domain.ProducerAgent || c.Provenance.ProducerInvocationID != producer ||
		c.Provenance.SensitivityClass != domain.SensitivityNormal || c.Provenance.HeadBinding != domain.HeadIndependent ||
		c.Provenance.SourceHeadSHA != "" {
		return "", "", errors.New("publication metadata is not one inline public Markdown claim from the current candidate producer")
	}
	text := c.Text.Content
	if err := screenPublicationText(text); err != nil {
		return "", "", err
	}
	if err := screenPublicationText(string(producer)); err != nil {
		return "", "", err
	}
	opening, description, found := strings.Cut(text, "\n")
	title := strings.TrimPrefix(opening, "# ")
	if !found || title == opening || title == "" || title != strings.TrimSpace(title) ||
		len(title) > maxProductionPublicationTitleBytes || strings.TrimSpace(description) == "" {
		return "", "", errors.New("publication metadata needs an opening '# ' title line (at most 256 bytes) and a nonempty whole-change description")
	}
	if strings.EqualFold(title, promptPlaceholderTitle) {
		return "", "", errors.New("publication metadata title is the prompt placeholder '" + promptPlaceholderTitle + "'; the agent must write its own title for the change")
	}
	body := fmt.Sprintf("## Agent-reported implementation (claim)\n\nProducer:\n\n<pre><code>%s</code></pre>\n\nArtifact digest: `%s`\n\n<pre>%s</pre>",
		html.EscapeString(string(producer)), c.Digest, html.EscapeString(strings.TrimSpace(description)))
	if p.SourceIssue != "" && !authoredPublicationRecipe(p.Recipe) {
		body += "\n\nSource issue: " + p.SourceIssue
	}
	if err := publish.ValidateCandidateBody(body); err != nil {
		return "", "", errors.New("publication metadata exceeds the public prose budget or conflicts with a publisher-owned section")
	}
	return title, body, nil
}

func screenPublicationText(text string) error {
	return screenPublicationTextWithin(text, maxPublicMetadataBytes)
}

func screenPublicationTextWithin(text string, maxBytes int) error {
	return publicationtext.Screen(text, maxBytes, false)
}
