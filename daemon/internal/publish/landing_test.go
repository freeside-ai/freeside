package publish

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

func TestLandingReads(t *testing.T) {
	t.Parallel()
	const record = "## Landing Record\n- **Mechanism:** `label`.\n- **Approval:** `approved`, added by a collaborator with the Approver\n permission; agents never add it.\n- **Approver permission:** `write`.\n- **Hand-back:** `needs-rework`.\n- **Reviewer:** `none`.\n"
	for _, mode := range []string{"complete", "review", "bot", "identity", "partial", "stack base", "wrong ref", "other policy", "label collision", "missing runs", "another PR"} {
		t.Run(mode, func(t *testing.T) {
			detail := strings.NewReplacer(`"head":{"sha"`, `"created_at":"2026-12-27T18:00:00Z","head":{"sha"`, `"ref":"main","repo":{"id":43,"full_name":"other/repo","owner":{"id":8}}`, `"ref":"change","repo":`+automationRepository, `"base":{"ref":"main"`, `"base":{"sha":"`+strings.Repeat("9", 40)+`","ref":"main"`).Replace(automationOpen)
			server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" && (r.Method != "POST" || r.URL.Path != "/graphql") {
					t.Error("forge write")
					return
				}
				switch r.URL.Path {
				case "/repos/owner/repo":
					_, _ = fmt.Fprint(w, strings.Replace(automationRepository, `"id":42`, `"id":42,"default_branch":"main"`, 1))
				case "/repos/owner/repo/pulls/9":
					_, _ = fmt.Fprint(w, detail)
				case "/repos/owner/repo/git/ref/heads/main", "/repos/owner/repo/git/ref/heads/change":
					branch := "main"
					sha := automationCommit
					if r.URL.Path == "/repos/owner/repo/git/ref/heads/change" {
						branch = "change"
						if mode != "wrong ref" {
							sha = automationHead
						}
					}
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"type":"commit","sha":"%s"}}`, branch, sha)
				case "/repos/owner/repo/contents/AGENTS.md":
					if r.URL.Query().Get("ref") != automationCommit {
						t.Error("untrusted policy ref")
					}
					policy := record
					switch mode {
					case "other policy":
						policy += record
					case "label collision":
						policy = strings.Replace(record, "needs-rework", "Approved", 1)
					case "review":
						policy = strings.Replace(record, "`none`.", "`checker`.\n- **Reviewer completion marker:** `summary-v1`.", 1)
					}
					_, _ = fmt.Fprintf(w, `{"path":"AGENTS.md","type":"file","encoding":"base64","size":%d,"content":"%s"}`, len(policy), base64.StdEncoding.EncodeToString([]byte(policy)))
				case "/repos/owner/repo/collaborators/owner/permission":
					id := 5
					if mode == "identity" {
						id++
					}
					_, _ = fmt.Fprintf(w, `{"permission":"write","user":{"type":"User","login":"owner","id":%d}}`, id)
				case "/graphql":
					raw, err := io.ReadAll(r.Body)
					if err != nil || !strings.Contains(string(raw), "query(") || strings.Contains(string(raw), "mutation") {
						t.Error("unexpected operation")
						return
					}
					nodes := ""
					key := "items"
					total := 0
					if strings.Contains(string(raw), "timelineItems") {
						key = "timelineItems"
						total = 1
						nodes = `{"__typename":"LabeledEvent","createdAt":"2026-12-27T18:59:00Z","id":"grant","actor":{"__typename":"User","login":"owner","databaseId":5},"label":{"name":"approved"},"labelable":{"id":"PR9"}}`
						switch mode {
						case "bot":
							nodes = strings.Replace(nodes, "User", "Bot", 1)
						case "complete":
							nodes = strings.Replace(nodes, "approved", "Approved", 1)
							total++
							nodes += `,{"__typename":"LabeledEvent","createdAt":"2026-12-27T19:00:00Z","id":"back","actor":{"__typename":"User","login":"owner","databaseId":5},"label":{"name":"Needs-Rework"},"labelable":{"id":"PR9"}}`
						}
					} else if strings.Contains(string(raw), "comments(first:") {
						total = 1
						body, err := json.Marshal("<!-- summary-v1 -->\n**Completed** on `" + automationHead + "`")
						if err != nil {
							t.Error(err)
						}
						nodes = `{"id":"summary","author":{"__typename":"Bot","databaseId":18,"login":"checker[bot]"},"body":` + string(body) + "}"
					} else if mode == "partial" {
						total = 1
					}
					_, _ = fmt.Fprintf(w, `{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR9","headRefOid":"%s","baseRefName":"main","headRefName":"change","state":"OPEN","updatedAt":"2026-12-27T19:01:00Z","%s":{"totalCount":%d,"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}}`, automationHead, key, total, nodes)
				case "/repos/owner/repo/actions/runs":
					if mode == "missing runs" {
						_, _ = fmt.Fprint(w, `{"total_count":0}`)
						return
					}
					pr := 9
					if mode == "another PR" {
						pr++
					}
					_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":4,"workflow_id":3,"run_number":2,"run_attempt":1,"event":"pull_request","head_branch":"change","head_sha":"%s","created_at":"2026-12-27T18:01:00Z","repository":%s,"head_repository":%s,"pull_requests":[{"number":%d,"base":{"ref":"main","repo":{"id":42}}}]}]}`, automationHead, automationRepository, automationRepository, pr)
				case "/repos/owner/repo/actions/runs/4/jobs":
					_, _ = fmt.Fprintf(w, `{"total_count":1,"jobs":[{"id":5,"run_id":4,"run_attempt":1,"head_sha":"%s","name":"required","status":"completed","conclusion":"success"}]}`, automationHead)
				default:
					t.Errorf("unexpected read %s", r.URL)
				}
			})))
			defer server.Close()
			r := NewAutomationReader(draftTestTokenSource{}, server.Client(), server.URL)
			w := AutomationWatch{Repo: "owner/repo", OwnerID: 7, Scope: domain.AutomationScope{RepositoryID: 42, Project: "project", Role: domain.LandApprovedPRs}}
			ctx := t.Context()
			scan, err := r.landingScan(w)
			if err != nil {
				t.Fatal(err)
			}
			pull, err := scan.observe(ctx, w, automationPR{Number: 9})
			if err != nil {
				t.Fatal(err)
			}
			target, err := r.LandingTarget(ctx, w)
			if (mode == "other policy" || mode == "label collision") && err != nil {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode == "stack base" {
				pull.BaseRef = "refs/heads/parent"
			}
			out, err := r.LandingFacts(ctx, w, pull, "grant", target)
			switch mode {
			case "complete":
				if err != nil || len(out.Runs) != 1 || out.Runs[0].BaseBranch != "main" || out.ActorID != 5 || out.Facts.OpenThreads == nil || len(out.Facts.Timeline) != 2 || out.LastHandBack.IsZero() || !target.HandedBack([]string{"Needs-Rework"}) {
					t.Fatal(out, err)
				}
			case "review":
				if err != nil || len(out.ReviewerIDs) != 1 || out.ReviewerIDs[0] != 18 || len(out.Facts.CompletedReviews) != 1 || out.Facts.CompletedReviews[0] != automationHead {
					t.Fatal("missing completed review", out, err)
				}
			default:
				if err == nil {
					t.Fatal("accepted", mode)
				}
			}
		})
	}
}

func TestLandingReviewRejectsIncompleteSummaries(t *testing.T) {
	t.Parallel()
	target := LandingTarget{Reviewer: "checker", CompletionMarker: "summary-v1"}
	n := landingReviewNode{Author: landingActor{Type: "Bot", Login: "checker", DatabaseID: 18}}
	for _, body := range []string{
		"<!-- summary-v1 -->\nPending `" + automationHead + "`",
		"**Completed** `" + automationHead + "`",
		"<!-- summary-v10 -->\n**Completed** `" + automationHead + "`",
		"<!-- summary-v1 -->\n> **Completed** `" + automationHead + "`",
		"<!-- summary-v1 -->\n**Completed** `" + automationHead[:7] + "`",
		"<!-- summary-v1 -->\n**Completed** `" + automationCommit + "`\nPending `" + automationHead + "`",
	} {
		n.Body = body
		if n.completed(target, automationHead) {
			t.Fatal("accepted incomplete summary", body)
		}
	}
	n.Author.Type = "User"
	n.Body = "<!-- summary-v1 -->\n**Completed** `" + automationHead + "`"
	if n.completed(target, automationHead) {
		t.Fatal("accepted a user as the review bot")
	}
}
