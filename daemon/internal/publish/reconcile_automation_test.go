package publish

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strayrequest"
)

const (
	automationRepository = `{"id":42,"full_name":"owner/repo","owner":{"id":7}}`
	automationHead       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	automationCommit     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	automationOpen       = `{"number":9,"node_id":"PR9","state":"open","draft":false,"merged":false,"updated_at":"2026-12-27T19:01:00Z","labels":[{"name":"approved"}],
"head":{"sha":"` + automationHead + `","ref":"main","repo":{"id":43,"full_name":"other/repo","owner":{"id":8}}},
"base":{"ref":"main","repo":` + automationRepository + `}}`
)

func automationMerged() string {
	return strings.Replace(automationOpen, `"state":"open","draft":false,"merged":false`, `"state":"closed","draft":false,"merged":true,"merged_at":"2026-12-27T19:00:00Z","closed_at":"2026-12-27T19:00:00Z","merge_commit_sha":"`+automationCommit+`"`, 1)
}

func discoverFixture(t *testing.T, role domain.AutomationRole, handler http.HandlerFunc, known ...int) ([]AutomationPull, error) {
	t.Helper()
	server := httptest.NewServer(strayrequest.Ignore(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && (r.Method != http.MethodPost || r.URL.Path != "/graphql") {
			t.Errorf("unexpected write %s", r.URL.Path)
			http.Error(w, "write", http.StatusBadRequest)
			return
		}
		handler(w, r)
	})))
	defer server.Close()
	watch := AutomationWatch{Repo: "owner/repo", OwnerID: 7, Cutoff: time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC).Unix(), Scope: domain.AutomationScope{Project: "project", RepositoryID: 42, Role: role}}
	watch.Known = map[int]bool{}
	for _, n := range known {
		watch.Known[n] = true
	}
	return NewAutomationReader(draftTestTokenSource{}, server.Client(), server.URL).Discover(t.Context(), watch)
}

func TestAutomationClosedHistory(t *testing.T) {
	t.Parallel()
	const unmerged = `{"number":8,"node_id":"PR8","state":"closed","merged":false,"merged_at":null,"closed_at":"2026-12-27T19:00:00Z","updated_at":"2026-12-27T19:01:00Z","head":{"repo":null},"base":{"ref":"main","repo":` + automationRepository + `}}`
	for _, role := range domain.AllAutomationRoles {
		pulls, err := discoverFixture(t, role, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo":
				_, _ = fmt.Fprint(w, automationRepository)
			case "/repos/owner/repo/pulls":
				if r.URL.Query().Get("state") == "open" {
					_, _ = fmt.Fprint(w, "[]")
					return
				}
				_, _ = fmt.Fprintf(w, "[%s,%s]", unmerged, automationMerged())
			case "/repos/owner/repo/pulls/8":
				_, _ = fmt.Fprint(w, unmerged)
			default:
				t.Errorf("unnecessary closed PR history request: %s", r.URL)
				http.NotFound(w, r)
			}
		}, 9)
		if err != nil {
			t.Fatal(err)
		}
		if role == domain.MergeCleanup && (len(pulls) != 1 || pulls[0].Number != 9 || pulls[0].MergedAt == nil) {
			t.Fatalf("missing merge: %v", pulls)
		}
	}
}

func TestAutomationMissingKnownMergeLeavesGap(t *testing.T) {
	t.Parallel()
	pulls, err := discoverFixture(t, domain.MergeCleanup, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo":
			_, _ = fmt.Fprint(w, automationRepository)
		case "/repos/owner/repo/pulls":
			_, _ = fmt.Fprint(w, "[]")
		case "/repos/owner/repo/pulls/9":
			_, _ = fmt.Fprint(w, automationMerged())
		default:
			http.NotFound(w, r)
		}
	}, 9)
	if err == nil || len(pulls) != 1 || pulls[0].Number != 9 || pulls[0].MergedAt == nil {
		t.Fatalf("recovery: %v %v", pulls, err)
	}
}

func TestAutomationMergeIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ from, to string }{
		{"", ""},
		{`"number":9`, `"number":10`},
		{`"id":42`, `"id":41`},
		{`"id":7`, `"id":8`},
		{`"id":43`, `"id":42`},
		{"other/repo", "owner/repo"},
		{`"ref":"main"`, `"ref":"other"`},
		{`"base":{"ref":"main"`, `"base":{"ref":"release"`},
		{automationHead, automationCommit},
		{automationCommit, ""},
		{`"merged":true`, `"merged":false`},
		{"closed_at", "absent"},
		{"merged_at", "absent"},
	} {
		pulls, err := discoverFixture(t, domain.MergeCleanup, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo":
				_, _ = fmt.Fprint(w, automationRepository)
			case "/repos/owner/repo/pulls":
				_, _ = fmt.Fprintf(w, "[%s]", automationMerged())
			case "/repos/owner/repo/pulls/9":
				_, _ = fmt.Fprint(w, strings.Replace(automationMerged(), tc.from, tc.to, 1))
			default:
				t.Errorf("unexpected request %s", r.URL)
				http.NotFound(w, r)
			}
		})
		if tc.from == "" {
			if err != nil || len(pulls) != 1 || pulls[0].HeadRepositoryID != 43 || pulls[0].BaseRef != pulls[0].HeadRef || pulls[0].MergedAt == nil {
				t.Fatalf("fork merge: %v %v", pulls, err)
			}
		} else if err == nil || len(pulls) > 0 {
			t.Errorf("accepted %q -> %q", tc.from, tc.to)
		}
	}
}

func TestAutomationPageCoverage(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stable", "shift", "outage", "rebound", "wrong collection", "redirect", "truncated", "bad chronology", "changed link", "missing next", "short list", "boundary duplicate"} {
		t.Run(mode, func(t *testing.T) {
			repos := 0
			pulls, err := discoverFixture(t, domain.MergeCleanup, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo":
					repos++
					if mode == "rebound" && repos == 2 {
						_, _ = fmt.Fprint(w, strings.Replace(automationRepository, "42", "45", 1))
						return
					}
					_, _ = fmt.Fprint(w, automationRepository)
				case "/repos/owner/repo/pulls":
					n := 1
					if raw := r.URL.Query().Get("page"); raw != "" {
						n, _ = strconv.Atoi(raw)
					}
					if n == 2 && mode == "outage" {
						http.Error(w, "outage", http.StatusServiceUnavailable)
						return
					}
					if mode == "redirect" {
						http.Redirect(w, r, "/foreign", http.StatusMovedPermanently)
						return
					}
					if mode == "truncated" {
						_, _ = fmt.Fprint(w, "[")
						return
					}
					if n < 11 {
						q := r.URL.Query()
						q.Set("page", strconv.Itoa(n+1))
						if mode == "wrong collection" {
							q.Set("state", "closed")
						}
						w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/42/pulls?%s>; rel="next"`, r.Host, q.Encode()))
					}
					if n == 1 {
						if mode == "short list" {
							w.Header().Add("Link", fmt.Sprintf(`<http://%s/repositories/42/pulls?%s&page=12>; rel="last"`, r.Host, r.URL.RawQuery))
						}
						if mode == "bad chronology" {
							_, _ = fmt.Fprintf(w, "[%s]", strings.Replace(automationMerged(), "19:01:00", "17:01:00", 1))
							return
						}
						w.Header().Set("ETag", `"one"`)
						if r.Header.Get("If-None-Match") != "" {
							w.WriteHeader(http.StatusNotModified)
							return
						}
					}
					if n == 11 {
						if mode == "boundary duplicate" {
							_, _ = fmt.Fprintf(w, "[%s]", strings.NewReplacer(`"number":9`, `"number":101`, "PR9", "PR101", "19:01:00", "17:00:00").Replace(automationOpen))
							return
						}
						q := r.URL.Query()
						q.Set("page", "12")
						if mode == "changed link" && r.Header.Get("If-None-Match") != "" {
							w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/42/pulls?%s>; rel="next"`, r.Host, q.Encode()))
							w.WriteHeader(http.StatusNotModified)
							return
						}
						if mode == "missing next" {
							w.Header().Set("Link", fmt.Sprintf(`<http://%s/repositories/42/pulls?%s>; rel="last"`, r.Host, q.Encode()))
						}
						if mode == "shift" && r.Header.Get("If-None-Match") != "" {
							_, _ = fmt.Fprint(w, "[]")
							return
						}
						w.Header().Set("ETag", `"last"`)
						_, _ = fmt.Fprintf(w, "[%s]", automationMerged())
						return
					}
					_, _ = fmt.Fprintf(w, "[%s]", strings.NewReplacer(`"number":9`, fmt.Sprintf(`"number":%d`, 100+n), "PR9", fmt.Sprintf("PR%d", 100+n)).Replace(automationOpen))
				case "/repos/owner/repo/pulls/9":
					_, _ = fmt.Fprint(w, automationMerged())
				default:
					t.Errorf("followed unexpected link %s", r.URL)
					http.NotFound(w, r)
				}
			})
			if mode == "stable" {
				if err != nil || len(pulls) != 1 || pulls[0].Number != 9 {
					t.Fatalf("long scan: %v %v", pulls, err)
				}
			} else if err == nil || len(pulls) != 0 {
				t.Fatalf("accepted incomplete pages %v", pulls)
			}
		})
	}
}

func TestAutomationTimelineProvenance(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"complete", "other PR", "other repo", "partial", "missing actor", "mismatched head", "missing push"} {
		t.Run(mode, func(t *testing.T) {
			pulls, err := discoverFixture(t, domain.LandApprovedPRs, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo":
					_, _ = fmt.Fprint(w, automationRepository)
				case "/repos/owner/repo/pulls":
					_, _ = fmt.Fprintf(w, "[%s]", automationOpen)
				case "/repos/owner/repo/pulls/9":
					_, _ = fmt.Fprint(w, automationOpen)
				case "/graphql":
					body, err := io.ReadAll(r.Body)
					if err != nil || !strings.Contains(string(body), "query(") || strings.Contains(string(body), "mutation") {
						t.Error("expected a timeline query")
					}
					response := `{"data":{"repository":{"databaseId":42,"pullRequest":{"id":"PR9","headRefOid":"` + automationHead + `","baseRefName":"main","headRefName":"main","state":"OPEN","updatedAt":"2026-12-27T19:01:00Z","timelineItems":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"more"},"nodes":[{"__typename":"LabeledEvent","createdAt":"2026-12-27T18:59:00Z","id":"grant","actor":{"databaseId":5},"label":{"name":"approved"},"labelable":{"id":"PR9"}}]}}}}}`
					if strings.Contains(string(body), `"cursor":"more"`) {
						response = strings.Replace(response, `"hasNextPage":true`, `"hasNextPage":false`, 1)
						response = strings.Replace(response, `"nodes":[`, `"nodes":[{"__typename":"HeadRefForcePushedEvent","id":"push","createdAt":"2026-12-27T19:00:00Z","actor":{"databaseId":8},"pullRequest":{"id":"PR9"},"beforeCommit":{"oid":"`+automationCommit+`"},"afterCommit":{"oid":"`+automationHead+`"}},`, 1)
					}
					switch mode {
					case "other repo":
						response = strings.Replace(response, `"databaseId":42`, `"databaseId":99`, 1)
					case "other PR":
						response = strings.Replace(response, `"labelable":{"id":"PR9"`, `"labelable":{"id":"PR8"`, 1)
					case "partial":
						response = strings.Replace(response, `"totalCount":2`, `"totalCount":3`, 1)
					case "missing actor":
						response = strings.Replace(response, "databaseId", "id", 1)
					case "mismatched head":
						response = strings.Replace(response, automationHead, automationCommit, 1)
					case "missing push":
						response = strings.Replace(response, "beforeCommit", "absent", 1)
					}
					_, _ = fmt.Fprint(w, response)
				default:
					t.Errorf("unexpected request %s", r.URL)
					http.NotFound(w, r)
				}
			})
			if mode == "complete" {
				if err != nil || len(pulls) != 1 || len(pulls[0].History) != 2 || pulls[0].History[0].ActorID != 5 || pulls[0].History[1].Before != automationCommit {
					t.Fatalf("history: %v %v", pulls, err)
				}
			} else if err == nil || len(pulls) != 0 {
				t.Fatal("accepted invalid timeline")
			}
		})
	}
}
