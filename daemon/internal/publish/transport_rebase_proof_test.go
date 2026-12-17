package publish

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/execfixture"
)

type rebaseFixture struct {
	remote       *localRemote
	reviewedBase string
	reviewedHead string
}

func newRebaseFixture(t *testing.T) *rebaseFixture {
	t.Helper()
	remote := newLocalRemote(t)
	remote.commitOn(t, "feat/pr", "pr1.txt", "one\n")
	reviewedHead := remote.commitOn(t, "feat/pr", "pr2.txt", "two\n")
	reviewedBase := remote.commitOn(t, "main", "main.txt", "main\n")
	gitOut(t, remote.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	return &rebaseFixture{remote: remote, reviewedBase: reviewedBase, reviewedHead: reviewedHead}
}

func (f *rebaseFixture) land(t *testing.T, rewrite func(work string)) string {
	t.Helper()
	work := f.remote.work
	gitOut(t, work, "checkout", "-B", "landing", f.reviewedHead)
	rewrite(work)
	landed := gitOut(t, work, "rev-parse", "HEAD")
	gitOut(t, work, "push", "--force", f.remote.bare, landed+":refs/pull/450/head")
	gitOut(t, work, "push", f.remote.bare, ":feat/pr")
	return landed
}

func (f *rebaseFixture) prove(t *testing.T, landed string) RebaseProof {
	t.Helper()
	co := f.remote.fetchBase(t, f.reviewedBase)
	if err := f.remote.transport.FetchPullHead(t.Context(), co, 450, landed, f.reviewedHead); err != nil {
		t.Fatalf("FetchPullHead: %v", err)
	}
	proof, err := f.remote.transport.ProveRebase(t.Context(), co, f.reviewedBase, f.reviewedHead, landed)
	if err != nil {
		t.Fatalf("ProveRebase: %v", err)
	}
	if at := gitOut(t, co.Dir(), "rev-parse", "HEAD"); at != f.reviewedBase {
		t.Errorf("HEAD = %s, want the base %s", at, f.reviewedBase)
	}
	return proof
}

func (r *localRemote) mergedTree(t *testing.T, base, head string) string {
	t.Helper()
	return gitOut(t, r.work, "merge-tree", "--write-tree", base, head)
}

func writeAndCommit(t *testing.T, work, path, content, message string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(work, path), []byte(content), 0o600); err != nil { //nolint:gosec // test-only fixture path
		t.Fatal(err)
	}
	gitOut(t, work, "add", path)
	gitOut(t, work, "commit", "-m", message)
}

func TestProveRebaseProvesACleanRebase(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })

	proof := f.prove(t, landed)
	if !proof.Proven || proof.Detail != "" {
		t.Fatalf("clean rebase = %+v, want proven", proof)
	}
	if want := gitOut(t, f.remote.work, "rev-parse", landed+"^{tree}"); proof.TreeSHA != want {
		t.Errorf("tree = %s, want the landed tree %s", proof.TreeSHA, want)
	}
}

func (f *rebaseFixture) advanceByMerge(t *testing.T, path string) (merge, sideHead string) {
	t.Helper()
	work := f.remote.work
	gitOut(t, work, "checkout", "-q", "-B", "side", gitOut(t, f.remote.bare, "rev-parse", "main"))
	writeAndCommit(t, work, path, path+"\n", "side: "+path)
	sideHead = gitOut(t, work, "rev-parse", "HEAD")
	return f.mergeIntoMain(t, sideHead), sideHead
}

func (f *rebaseFixture) mergeIntoMain(t *testing.T, head string) string {
	t.Helper()
	work := f.remote.work
	gitOut(t, work, "checkout", "-q", "-B", "main", gitOut(t, f.remote.bare, "rev-parse", "main"))
	gitOut(t, work, "merge", "-q", "--no-ff", "-m", "merge "+head, head)
	gitOut(t, work, "push", "-q", f.remote.bare, "main:main")
	return gitOut(t, work, "rev-parse", "HEAD")
}

func TestProveRebaseProvesARebaseOntoAnInterveningTargetMerge(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	reviewedTree := f.remote.mergedTree(t, f.reviewedBase, f.reviewedHead)
	landingBase, _ := f.advanceByMerge(t, "side.txt")
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", landingBase) })
	landedTree := gitOut(t, f.remote.work, "rev-parse", landed+"^{tree}")

	check := func(when string) {
		t.Helper()
		proof := f.prove(t, landed)
		want := RebaseProof{
			Proven: true, TreeSHA: reviewedTree, LandingBaseSHA: landingBase, LandingTreeSHA: landedTree,
		}
		if proof != want {
			t.Errorf("%s: proof = %+v, want %+v", when, proof, want)
		}
	}
	check("before the merge")
	f.mergeIntoMain(t, landed)
	check("after the merge")
	f.advanceByMerge(t, "later.txt")
	check("after a later advance")
}

func TestProveRebaseRefusesRewrittenHeads(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		rewrite func(t *testing.T, f *rebaseFixture, work string)
		detail  string
	}{
		{
			name: "content change",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "rebase", f.reviewedBase)
				if err := os.WriteFile(filepath.Join(work, "pr2.txt"), []byte("changed\n"), 0o600); err != nil { //nolint:gosec // test-only fixture path
					t.Fatal(err)
				}
				gitOut(t, work, "commit", "-a", "--amend", "--no-edit")
			},
			detail: "range-diff does not pair",
		},
		{
			name: "squash",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "rebase", f.reviewedBase)
				gitOut(t, work, "reset", "--soft", f.reviewedBase)
				gitOut(t, work, "commit", "-m", "squashed")
			},
			detail: "range-diff does not pair",
		},
		{
			name: "reworded message",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "rebase", f.reviewedBase)
				gitOut(t, work, "commit", "--amend", "-m", "feat/pr: pr2.txt, reflowed")
			},
			detail: "range-diff does not pair",
		},
		{
			name: "newer base the target branch never held",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "checkout", "-q", "-B", "untrusted", f.reviewedBase)
				writeAndCommit(t, work, "newer.txt", "newer\n", "main: newer.txt")
				gitOut(t, work, "checkout", "-q", "-B", "landing", f.reviewedHead)
				gitOut(t, work, "rebase", "untrusted")
			},
			detail: "range-diff does not pair",
		},
		{
			name: "older base",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "commit", "--amend", "--no-edit", "--date=@1 +0000")
			},
			detail: "the head does not descend from the reviewed base",
		},
		{
			name: "merge commit",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "rebase", f.reviewedBase)
				merge := gitOut(t, work, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-p", f.reviewedBase, "-m", "merge")
				gitOut(t, work, "reset", "-q", "--hard", merge)
			},
			detail: "the head adds a merge commit",
		},
		{
			name: "reordered commits",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", f.reviewedBase)
				gitOut(t, work, "cherry-pick", f.reviewedHead)
				gitOut(t, work, "cherry-pick", f.reviewedHead+"^")
			},
			detail: "range-diff pairs the reviewed commits out of order",
		},
		{
			name: "extra commit",
			rewrite: func(t *testing.T, f *rebaseFixture, work string) {
				gitOut(t, work, "rebase", f.reviewedBase)
				writeAndCommit(t, work, "extra.txt", "extra\n", "extra")
			},
			detail: "range-diff does not pair",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRebaseFixture(t)
			landed := f.land(t, func(work string) { tc.rewrite(t, f, work) })
			proof := f.prove(t, landed)
			if proof.Proven {
				t.Fatalf("%s proved: %+v", tc.name, proof)
			}
			if !strings.HasPrefix(proof.Detail, tc.detail) {
				t.Errorf("detail = %q, want prefix %q", proof.Detail, tc.detail)
			}
			if proof.TreeSHA == "" {
				t.Error("a refusal after the merge was built lost the reviewed tree")
			}
		})
	}
}

func TestProveRebaseProvesRebasesOntoANewerBase(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T, remote *localRemote) (reviewedHead, reviewedBase, landingBase string){
		"one commit": func(t *testing.T, remote *localRemote) (string, string, string) {
			head := remote.commitOn(t, "feat/pr", "pr.txt", "one\n")
			base := remote.commitOn(t, "main", "main.txt", "main\n")
			return head, base, remote.commitOn(t, "main", "newer.txt", "newer\n")
		},
		"a file the target also changed": func(t *testing.T, remote *localRemote) (string, string, string) {
			lines := strings.Split(strings.Repeat("line\n", 40), "\n")
			base := remote.commitOn(t, "main", "shared.txt", strings.Join(lines, "\n"))
			lines[2] = "reviewed"
			remote.commitOn(t, "feat/pr", "shared.txt", strings.Join(lines, "\n"))
			lines[3] = "reviewed again"
			head := remote.commitOn(t, "feat/pr", "shared.txt", strings.Join(lines, "\n"))
			lines[2], lines[3], lines[35] = "line", "line", "target"
			return head, base, remote.commitOn(t, "main", "shared.txt", strings.Join(lines, "\n"))
		},
		"a file whose mode alone the target changed": func(t *testing.T, remote *localRemote) (string, string, string) {
			base := remote.commitOn(t, "main", "run.sh", "echo one\n")
			gitOut(t, remote.work, "branch", "-f", "feat/pr", base)
			head := remote.commitOn(t, "feat/pr", "run.sh", "echo two\n")
			gitOut(t, remote.work, "checkout", "-q", "main")
			gitOut(t, remote.work, "update-index", "--chmod=+x", "run.sh")
			gitOut(t, remote.work, "commit", "-q", "-m", "main: make run.sh executable")
			gitOut(t, remote.work, "checkout", "-q", "--", "run.sh")
			gitOut(t, remote.work, "push", "-q", remote.bare, "main")
			return head, base, gitOut(t, remote.work, "rev-parse", "HEAD")
		},
		"binary content and modes": func(t *testing.T, remote *localRemote) (string, string, string) {
			remote.commitOn(t, "feat/pr", "x.bin", "A\x00")
			gitOut(t, remote.work, "update-index", "--chmod=+x", "x.bin")
			gitOut(t, remote.work, "commit", "-q", "-m", "mode")
			gitOut(t, remote.work, "checkout", "-q", "--", "x.bin")
			gitOut(t, remote.work, "push", "-q", remote.bare, "feat/pr")
			head := gitOut(t, remote.work, "rev-parse", "HEAD")
			base := remote.commitOn(t, "main", "main.txt", "main\n")
			return head, base, remote.commitOn(t, "main", "newer.bin", "N\x00")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := newLocalRemote(t)
			gitOut(t, remote.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
			reviewedHead, reviewedBase, landingBase := setup(t, remote)
			f := &rebaseFixture{remote: remote, reviewedBase: reviewedBase, reviewedHead: reviewedHead}
			landed := f.land(t, func(work string) { gitOut(t, work, "rebase", landingBase) })
			proof := f.prove(t, landed)
			if !proof.Proven || proof.LandingBaseSHA != landingBase ||
				proof.LandingTreeSHA != gitOut(t, remote.work, "rev-parse", landed+"^{tree}") {
				t.Fatalf("proof = %+v, want proven on %s", proof, landingBase)
			}
		})
	}
}

func TestProveRebaseRefusesUnprovenLandingBases(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		land   func(t *testing.T, f *rebaseFixture) string
		detail string
	}{
		"a target merge's side parent": {
			land: func(t *testing.T, f *rebaseFixture) string {
				_, side := f.advanceByMerge(t, "side.txt")
				return f.land(t, func(work string) { gitOut(t, work, "rebase", side) })
			},
			detail: "range-diff does not pair",
		},
		"an extra commit that only a target merge's side carries": {
			land: func(t *testing.T, f *rebaseFixture) string {
				landingBase, _ := f.advanceByMerge(t, "side.txt")
				landed := f.land(t, func(work string) {
					gitOut(t, work, "checkout", "-q", "-B", "landing", landingBase)
					writeAndCommit(t, work, "extra.txt", "extra\n", "extra")
					gitOut(t, work, "cherry-pick", f.reviewedBase+".."+f.reviewedHead)
				})
				f.mergeIntoMain(t, landed)
				return landed
			},
			detail: "range-diff does not pair",
		},
		"a target that took the pull request's first commit as its own": {
			land: func(t *testing.T, f *rebaseFixture) string {
				landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
				gitOut(t, f.remote.work, "push", "-q", f.remote.bare, landed+"^:refs/heads/main")
				return landed
			},
			detail: "range-diff does not pair",
		},
		"a newer base under a target fast-forwarded to the head": {
			land: func(t *testing.T, f *rebaseFixture) string {
				landingBase, _ := f.advanceByMerge(t, "side.txt")
				landed := f.land(t, func(work string) { gitOut(t, work, "rebase", landingBase) })
				gitOut(t, f.remote.work, "push", "-q", f.remote.bare, landed+":refs/heads/main")
				return landed
			},
			detail: "the head adds a merge commit",
		},
		"a target whose first-parent line skips the reviewed base": {
			land: func(t *testing.T, f *rebaseFixture) string {
				work := f.remote.work
				gitOut(t, work, "checkout", "-q", "-B", "foxtrot", f.reviewedBase+"^")
				writeAndCommit(t, work, "other.txt", "other\n", "other")
				gitOut(t, work, "merge", "-q", "--no-ff", "-m", "foxtrot", f.reviewedBase)
				gitOut(t, work, "push", "-q", f.remote.bare, "foxtrot:main")
				return f.land(t, func(work string) { gitOut(t, work, "rebase", "foxtrot") })
			},
			detail: "the reviewed base is not on the target branch's first-parent line",
		},
		"an unchanged rebase onto a reviewed base only a target merge's side holds": {
			land: func(t *testing.T, f *rebaseFixture) string {
				work := f.remote.work
				gitOut(t, work, "checkout", "-q", "-B", "foxtrot", f.reviewedBase+"^")
				writeAndCommit(t, work, "other.txt", "other\n", "other")
				gitOut(t, work, "merge", "-q", "--no-ff", "-m", "foxtrot", f.reviewedBase)
				gitOut(t, work, "push", "-q", f.remote.bare, "foxtrot:main")
				landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
				f.mergeIntoMain(t, landed)
				return landed
			},
			detail: "the reviewed base is not on the target branch's first-parent line",
		},
		"an extra commit over a target fast-forwarded to the reviewed head": {
			land: func(t *testing.T, f *rebaseFixture) string {
				work := f.remote.work
				gitOut(t, work, "checkout", "-q", "-B", "reviewed", f.reviewedHead)
				gitOut(t, work, "rebase", f.reviewedBase)
				f.reviewedHead = gitOut(t, work, "rev-parse", "HEAD")
				gitOut(t, work, "push", "-q", f.remote.bare, f.reviewedHead+":refs/heads/main")
				return f.land(t, func(work string) { writeAndCommit(t, work, "extra.txt", "extra\n", "extra") })
			},
			detail: "the target branch already holds the reviewed head",
		},
		"a landing base the reviewed head conflicts with": {
			land: func(t *testing.T, f *rebaseFixture) string {
				landingBase := f.remote.commitOn(t, "main", "pr2.txt", "taken\n")
				return f.land(t, func(work string) {
					gitOut(t, work, "rebase", "-X", "theirs", landingBase)
				})
			},
			detail: "the reviewed head does not merge cleanly into the landing base",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRebaseFixture(t)
			proof := f.prove(t, tc.land(t, f))
			if proof.Proven || !strings.HasPrefix(proof.Detail, tc.detail) {
				t.Fatalf("proof = %+v, want refusal %q", proof, tc.detail)
			}
		})
	}
}

func TestProveRebaseKeepsTheReviewedBaseWhenTheTargetFastForwardsToTheHead(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
	gitOut(t, f.remote.work, "push", "-q", f.remote.bare, landed+":refs/heads/main")
	if proof := f.prove(t, landed); !proof.Proven || proof.LandingBaseSHA != "" || proof.LandingTreeSHA != "" {
		t.Fatalf("proof = %+v, want a proof on the reviewed base alone", proof)
	}
}

func TestProveRebaseRefusesRewrittenSeriesOnANewerBase(t *testing.T) {
	t.Parallel()
	commitTree := func(t *testing.T, work, tree, parent, from, suffix string) string {
		t.Helper()
		message := filepath.Join(t.TempDir(), "message")
		content := gitOut(t, work, "log", "-1", "--format=%B", from) + "\n" + suffix
		if err := os.WriteFile(message, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return gitOut(t, work, "commit-tree", tree, "-p", parent, "-F", message)
	}
	for name, tc := range map[string]struct {
		rewrite func(t *testing.T, f *rebaseFixture, work, landingBase string)
		detail  string
	}{
		"extra commit": {
			rewrite: func(t *testing.T, _ *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "rebase", landingBase)
				writeAndCommit(t, work, "extra.txt", "extra\n", "extra")
			},
			detail: "range-diff does not pair",
		},
		"dropped commit": {
			rewrite: func(t *testing.T, f *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", landingBase)
				gitOut(t, work, "cherry-pick", f.reviewedHead)
			},
			detail: "range-diff does not pair",
		},
		"reordered commits": {
			rewrite: func(t *testing.T, f *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", landingBase)
				gitOut(t, work, "cherry-pick", f.reviewedHead, f.reviewedHead+"^")
			},
			detail: "range-diff pairs the reviewed commits out of order",
		},
		"squash": {
			rewrite: func(t *testing.T, _ *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "rebase", landingBase)
				gitOut(t, work, "reset", "--soft", landingBase)
				gitOut(t, work, "commit", "-m", "squashed")
			},
			detail: "range-diff does not pair",
		},
		"merge commit": {
			rewrite: func(t *testing.T, _ *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "rebase", landingBase)
				merge := gitOut(t, work, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-p", landingBase, "-m", "merge")
				gitOut(t, work, "reset", "-q", "--hard", merge)
			},
			detail: "the head adds a merge commit",
		},
		"mode change a later commit restores": {
			rewrite: func(t *testing.T, f *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", landingBase)
				gitOut(t, work, "cherry-pick", f.reviewedHead+"^")
				gitOut(t, work, "update-index", "--chmod=+x", "pr1.txt")
				gitOut(t, work, "commit", "-q", "--amend", "-C", f.reviewedHead+"^")
				gitOut(t, work, "read-tree", "--reset", "-u", gitOut(t, work, "merge-tree", "--write-tree", landingBase, f.reviewedHead))
				gitOut(t, work, "commit", "-q", "-C", f.reviewedHead)
			},
			detail: "range-diff does not pair",
		},
		"message whitespace": {
			rewrite: func(t *testing.T, _ *rebaseFixture, work, landingBase string) {
				gitOut(t, work, "rebase", landingBase)
				head := commitTree(t, work, "HEAD^{tree}", "HEAD^", "HEAD", "\n\n")
				gitOut(t, work, "reset", "-q", "--hard", head)
			},
			detail: "rebased commit",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRebaseFixture(t)
			landingBase, _ := f.advanceByMerge(t, "side.txt")
			landed := f.land(t, func(work string) { tc.rewrite(t, f, work, landingBase) })
			proof := f.prove(t, landed)
			if proof.Proven || !strings.HasPrefix(proof.Detail, tc.detail) || proof.LandingBaseSHA != landingBase {
				t.Fatalf("proof = %+v, want refusal %q on %s", proof, tc.detail, landingBase)
			}
		})
	}
}

func TestProveRebaseRefusesHiddenBinaryEditsToAFileTheTargetChanged(t *testing.T) {
	t.Parallel()
	stageEdit := func(t *testing.T, work string, step int, binary string) {
		t.Helper()
		for path, content := range map[string]string{"x.bin": binary, "step" + strconv.Itoa(step): "step\n"} {
			if err := os.WriteFile(filepath.Join(work, path), []byte(content), 0o600); err != nil { //nolint:gosec // test-only fixture path
				t.Fatal(err)
			}
		}
		gitOut(t, work, "add", "-A")
	}
	for name, tc := range map[string]struct {
		newer            bool
		reviewed, landed []string
		detail           string
	}{
		"restored, same base":       {false, []string{"B\x00", "C\x00"}, []string{"Z\x00evil", "C\x00"}, "does not merge cleanly into base"},
		"restored, newer base":      {true, []string{"B\x00", "C\x00"}, []string{"Z\x00evil", "C\x00"}, "does not merge cleanly into base"},
		"left in place, same base":  {false, []string{"C\x00"}, []string{"Z\x00evil"}, "is not the reviewed merge tree"},
		"left in place, newer base": {true, []string{"C\x00"}, []string{"Z\x00evil"}, "is not the reviewed merge tree"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := newLocalRemote(t)
			work := remote.work
			gitOut(t, remote.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
			remote.commitOn(t, "main", "x.bin", "A\x00")
			gitOut(t, work, "checkout", "-q", "-b", "feat/pr")
			var reviewed []string
			for i, content := range tc.reviewed {
				stageEdit(t, work, i, content)
				gitOut(t, work, "commit", "-q", "-m", "edit "+strconv.Itoa(i))
				reviewed = append(reviewed, gitOut(t, work, "rev-parse", "HEAD"))
			}
			gitOut(t, work, "push", "-q", remote.bare, "feat/pr")
			reviewedBase := remote.commitOn(t, "main", "x.bin", "C\x00")
			landingBase := reviewedBase
			if tc.newer {
				landingBase = remote.commitOn(t, "main", "main.txt", "main\n")
			}
			f := &rebaseFixture{remote: remote, reviewedBase: reviewedBase, reviewedHead: reviewed[len(reviewed)-1]}
			landed := f.land(t, func(work string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", landingBase)
				for i, content := range tc.landed {
					stageEdit(t, work, i, content)
					gitOut(t, work, "commit", "-q", "-C", reviewed[i])
				}
			})
			if proof := f.prove(t, landed); proof.Proven || !strings.Contains(proof.Detail, tc.detail) {
				t.Fatalf("proof = %+v, want refusal %q", proof, tc.detail)
			}
		})
	}
}

func TestProveRebaseRefusesAReviewedSeriesItCannotPairOneToOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		build  func(t *testing.T, remote *localRemote) (reviewedBase, reviewedHead string)
		detail string
	}{
		"a reviewed merge commit": {
			build: func(t *testing.T, remote *localRemote) (string, string) {
				remote.commitOn(t, "feat/pr", "pr.txt", "pr\n")
				base := remote.commitOn(t, "main", "main.txt", "main\n")
				gitOut(t, remote.work, "checkout", "-q", "feat/pr")
				gitOut(t, remote.work, "merge", "-q", "--no-ff", "-m", "update branch", base)
				return base, gitOut(t, remote.work, "rev-parse", "HEAD")
			},
			detail: "the reviewed commits include a merge commit",
		},
		"two fork points": {
			build: func(t *testing.T, remote *localRemote) (string, string) {
				ours := remote.commitOn(t, "main", "main.txt", "main\n")
				gitOut(t, remote.work, "checkout", "-q", "-B", "feat/pr", remote.baseSHA)
				writeAndCommit(t, remote.work, "pr.txt", "pr\n", "pr")
				theirs := gitOut(t, remote.work, "rev-parse", "HEAD")
				gitOut(t, remote.work, "merge", "-q", "--no-ff", "-m", "criss", ours)
				head := gitOut(t, remote.work, "rev-parse", "HEAD")
				gitOut(t, remote.work, "checkout", "-q", "main")
				gitOut(t, remote.work, "merge", "-q", "--no-ff", "-m", "cross", theirs)
				gitOut(t, remote.work, "push", "-q", remote.bare, "main:main")
				return gitOut(t, remote.work, "rev-parse", "HEAD"), head
			},
			detail: "the reviewed head has no single fork point",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote := newLocalRemote(t)
			gitOut(t, remote.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
			reviewedBase, reviewedHead := tc.build(t, remote)
			gitOut(t, remote.work, "push", "-q", "--force", remote.bare, reviewedHead+":refs/heads/feat/pr")
			f := &rebaseFixture{remote: remote, reviewedBase: reviewedBase, reviewedHead: reviewedHead}
			landed := f.land(t, func(work string) {
				gitOut(t, work, "checkout", "-q", "-B", "landing", reviewedBase)
				writeAndCommit(t, work, "landed.txt", "landed\n", "landed")
			})
			proof := f.prove(t, landed)
			if proof.Proven || !strings.HasPrefix(proof.Detail, tc.detail) {
				t.Fatalf("proof = %+v, want refusal %q", proof, tc.detail)
			}
		})
	}
}

func TestProveRebaseReachesNoVerdictWithoutTheFetchedTarget(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
	co := f.remote.fetchBase(t, f.reviewedBase)
	if err := f.remote.transport.FetchPullHead(t.Context(), co, 450, landed, f.reviewedHead); err != nil {
		t.Fatal(err)
	}
	gitOut(t, co.Dir(), "update-ref", "-d", transportBaseRef)
	proof, err := f.remote.transport.ProveRebase(t.Context(), co, f.reviewedBase, f.reviewedHead, landed)
	if !errors.Is(err, ErrGitTransport) || proof != (RebaseProof{}) {
		t.Fatalf("ProveRebase = %+v, %v; want no verdict and %v", proof, err, ErrGitTransport)
	}
}

func TestProveRebaseRefusesRewrittenBinaryHistory(t *testing.T) {
	t.Parallel()
	remote := newLocalRemote(t)
	remote.commitOn(t, "feat/pr", "x.bin", "A\x00")
	reviewedHead := remote.commitOn(t, "feat/pr", "x.bin", "B\x00")
	reviewedBase := remote.commitOn(t, "main", "main.txt", "main\n")
	gitOut(t, remote.bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	f := &rebaseFixture{remote: remote, reviewedBase: reviewedBase, reviewedHead: reviewedHead}

	clean := f.land(t, func(work string) { gitOut(t, work, "rebase", reviewedBase) })
	if proof := f.prove(t, clean); !proof.Proven {
		t.Fatalf("clean binary rebase = %+v, want proven", proof)
	}
	gitOut(t, remote.work, "push", remote.bare, reviewedHead+":refs/heads/feat/pr")
	forged := f.land(t, func(work string) {
		gitOut(t, work, "checkout", "-q", "-B", "landing", reviewedBase)
		gitOut(t, work, "cherry-pick", reviewedHead+"^")
		writeAndCommit(t, work, "x.bin", "Z\x00evil", "unused")
		gitOut(t, work, "reset", "-q", "--soft", "HEAD~2")
		gitOut(t, work, "commit", "-q", "-C", reviewedHead+"^")
		if err := os.WriteFile(filepath.Join(work, "x.bin"), []byte("B\x00"), 0o600); err != nil { //nolint:gosec // test-only fixture path
			t.Fatal(err)
		}
		gitOut(t, work, "commit", "-q", "-a", "-C", reviewedHead)
	})
	proof := f.prove(t, forged)
	if proof.Proven || !strings.Contains(proof.Detail, "to other content than reviewed commit") {
		t.Fatalf("forged binary history = %+v, want a blob refusal", proof)
	}
}

func TestFetchPullHeadReportsAnUnavailableReviewedHead(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
	gitOut(t, f.remote.work, "checkout", "-B", "local-only", f.reviewedBase)
	writeAndCommit(t, f.remote.work, "local.txt", "local\n", "never pushed")
	unpushed := gitOut(t, f.remote.work, "rev-parse", "HEAD")

	co := f.remote.fetchBase(t, f.reviewedBase)
	err := f.remote.transport.FetchPullHead(t.Context(), co, 450, landed, unpushed)
	if !errors.Is(err, ErrReviewedHeadUnavailable) {
		t.Fatalf("FetchPullHead = %v, want %v", err, ErrReviewedHeadUnavailable)
	}
}

func TestFetchPullHeadRefusesHeadsThePullRequestNeverHeld(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
	newer := f.remote.commitOn(t, "main", "newer.txt", "newer\n")
	co := f.remote.fetchBase(t, newer)

	err := f.remote.transport.FetchPullHead(t.Context(), co, 450, newer, f.reviewedHead)
	if !errors.Is(err, ErrRemoteMissingHead) {
		t.Errorf("base tip as the pull head = %v, want %v", err, ErrRemoteMissingHead)
	}
	err = f.remote.transport.FetchPullHead(t.Context(), co, 451, landed, f.reviewedHead)
	if !errors.Is(err, ErrRemoteMissingHead) {
		t.Errorf("missing pull ref = %v, want %v", err, ErrRemoteMissingHead)
	}
	if err := f.remote.transport.FetchPullHead(t.Context(), co, 0, landed, f.reviewedHead); err == nil {
		t.Error("pull request 0 accepted")
	}
}

func TestProveRebaseRequiresTheHeadInTheCheckout(t *testing.T) {
	t.Parallel()
	f := newRebaseFixture(t)
	landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
	co := f.remote.fetchBase(t, f.reviewedBase)
	_, err := f.remote.transport.ProveRebase(t.Context(), co, f.reviewedBase, f.reviewedHead, landed)
	if err == nil {
		t.Fatal("ProveRebase without the heads reached a verdict")
	}
	if _, err := f.remote.transport.ProveRebase(
		t.Context(), co, f.reviewedBase, f.reviewedHead, f.reviewedHead,
	); err == nil {
		t.Error("proving the reviewed head against itself reached a verdict")
	}
}

func TestRangeDiffMismatch(t *testing.T) {
	t.Parallel()
	identical := "1:  1111111 = 1:  2222222 feat: one\n2:  3333333 = 2:  4444444 feat: two\n"
	if got := rangeDiffMismatch([]byte(identical)); got != "" {
		t.Errorf("identical listing = %q, want none", got)
	}
	if got := rangeDiffMismatch(nil); got != "range-diff found no commits to pair" {
		t.Errorf("empty listing = %q", got)
	}
	hostile := "1:  1111111 = 1:  2222222 one\n2:  3333333 ! 2:  4444444 \x1b[2Jtwo\n    @@ diff\n"
	got := rangeDiffMismatch([]byte(hostile))
	if want := `range-diff does not pair the reviewed commits as identical: "2:  3333333 ! 2:  4444444 \x1b[2Jtwo"`; got != want {
		t.Errorf("hostile listing = %q, want %q", got, want)
	}
	for _, line := range []string{
		"-:  ------- > 1:  2222222 extra", "1:  1111111 < -:  ------- dropped", "1:  1111111 = 2:  2222222 moved",
	} {
		if got := rangeDiffMismatch([]byte(line + "\n")); got == "" {
			t.Errorf("%q passed", line)
		}
	}
	long := truncateDetail(strings.Repeat("x", domain.WorkUnitRebaseProofDetailLimit+10))
	if len(long) != domain.WorkUnitRebaseProofDetailLimit {
		t.Errorf("truncated detail is %d bytes, want %d", len(long), domain.WorkUnitRebaseProofDetailLimit)
	}
}

func TestProveRebaseRefusesOversizedListings(t *testing.T) {
	t.Parallel()
	for subcommand, want := range map[string]string{
		"rev-list":   "the target branch's first-parent listing exceeded its bound",
		"range-diff": "the range-diff listing exceeded its bound",
		"cat-file":   "a commit's message exceeded its bound",
		"diff-tree":  "a commit's change listing exceeded its bound",
	} {
		t.Run(subcommand, func(t *testing.T) {
			t.Parallel()
			f := newRebaseFixture(t)
			landed := f.land(t, func(work string) { gitOut(t, work, "rebase", f.reviewedBase) })
			co := f.remote.fetchBase(t, f.reviewedBase)
			if err := f.remote.transport.FetchPullHead(t.Context(), co, 450, landed, f.reviewedHead); err != nil {
				t.Fatal(err)
			}
			real, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in " + subcommand + ") head -c " +
				strconv.Itoa(maxRangeDiffListingBytes+1) + " /dev/zero | tr '\\000' x; exit 0;; esac; done\nexec '" +
				real + "' \"$@\"\n"
			wrapper := filepath.Join(t.TempDir(), "git")
			execfixture.Write(t, wrapper, []byte(script), 0o700)
			f.remote.transport.gitPath = wrapper
			proof, err := f.remote.transport.ProveRebase(t.Context(), co, f.reviewedBase, f.reviewedHead, landed)
			if err != nil || proof.Proven || proof.Detail != want {
				t.Errorf("ProveRebase = %+v, %v; want refusal %q", proof, err, want)
			}
		})
	}
}
