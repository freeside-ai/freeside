package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/credentialpattern"
)

const (
	anthropicFixture = "sk-ant-" + "oat01-fixture-not-a-token-0123"
	pemHeader        = "-----BEGIN " + "RSA PRIVATE KEY-----"
	gcpKeyIDSplit    = `"private_key_id":` + "\n  " + `"0123456789abcdef0123456789abcdef01234567"`
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runWith(t *testing.T, paths ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(strings.NewReader(strings.Join(paths, "\x00")+"\x00"), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestReportsEachMatchByFileLineAndRuleWithoutTheMatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clean := writeFile(t, dir, "clean.go", "package x\n\nconst prefix = \"sk-ant-\"\n")
	dirty := writeFile(t, dir, "dirty.txt", "line one\ntoken="+anthropicFixture+"\n\n"+pemHeader+"\n")

	code, stdout, stderr := runWith(t, clean, dirty)
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (stderr %q)", code, stderr)
	}
	want := dirty + ":2: anthropic_token\n" + dirty + ":4: pem_private_key\n"
	if stdout != want {
		t.Fatalf("stdout = %q, want %q", stdout, want)
	}
	if strings.Contains(stdout, anthropicFixture) || strings.Contains(stdout, pemHeader) {
		t.Fatal("output carries the matched text")
	}
}

func TestReportsMatchesInInputOrderWhenALaterFileFinishesFirst(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const largeLines = 200_000
	paths := []string{writeFile(t, dir, "large.txt", strings.Repeat("plain text line\n", largeLines)+anthropicFixture+"\n")}
	want := fmt.Sprintf("%s:%d: anthropic_token\n", paths[0], largeLines+1)
	for i := range 40 {
		content := "clean\n"
		if i%3 == 0 {
			content += pemHeader + "\n"
		}
		path := writeFile(t, dir, fmt.Sprintf("small-%02d.txt", i), content)
		paths = append(paths, path)
		if i%3 == 0 {
			want += path + ":2: pem_private_key\n"
		}
	}

	code, stdout, stderr := runWith(t, paths...)
	if code != 1 || stdout != want {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and %q", code, stdout, stderr, want)
	}

	missing := filepath.Join(dir, "missing.go")
	code, stdout, stderr = runWith(t, append([]string{paths[1], missing}, paths[2:]...)...)
	if code != 2 || stdout != paths[1]+":2: pem_private_key\n" || !strings.Contains(stderr, "missing.go") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 2 after only the earlier file's match", code, stdout, stderr)
	}
}

func TestFindsAMatchOfEveryRule(t *testing.T) {
	t.Parallel()
	x40 := strings.Repeat("x", 40)
	samples := map[string][]string{
		"anthropic_token":            {anthropicFixture},
		"github_token":               {"ghs" + "_" + x40},
		"github_pat":                 {"github" + "_pat_" + x40},
		"aws_access_key_id":          {"AK" + "IA0123456789ABCDEF", "AS" + "IA0123456789ABCDEF"},
		"slack_token":                {"xox" + "b-0123456789"},
		"pem_private_key":            {pemHeader},
		"gcp_service_account_key":    {gcpKeyIDSplit},
		"google_oauth_access_token":  {"ya" + "29." + x40},
		"google_oauth_refresh_token": {"1/" + "/" + x40},
		"openai_api_key": {
			"sk-" + "proj-" + x40, "sk-" + "svcacct-" + x40, "sk-" + "admin-" + x40, "sk-" + "None-" + x40,
			`\n` + "sk-" + "proj-" + x40, "sk-" + x40[:20] + "T3Blbk" + "FJ" + x40[:20],
		},
		"openai_oauth_token": {
			"ey" + "J" + x40 + ".ey" + "JodHRwczovL2FwaS5vcGVuYWkuY29t" + x40 + "." + x40,
		},
		"openai_oauth_refresh_token": {"rt" + ".1." + x40, `\n` + "rt" + ".1." + x40},
	}
	for _, rule := range credentialpattern.All() {
		if len(samples[rule.ID]) == 0 {
			t.Errorf("rule %s has no sample", rule.ID)
		}
		for i, sample := range samples[rule.ID] {
			path := writeFile(t, t.TempDir(), "sample.txt", "line one\n"+sample+"\n")
			if code, stdout, _ := runWith(t, path); code != 1 || stdout != path+":2: "+rule.ID+"\n" {
				t.Errorf("rule %s sample %d: exit %d, stdout %q; want 1 and one match at line 2", rule.ID, i, code, stdout)
			}
		}
	}
}

func TestSkipsAFileOnlyWhenNoMatchIsPossible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ pattern, content string }{
		{`(?i)token`, "TOKEN"},
		{`(?:abc)?x[0-9]+`, "x1"},
		{`(?:abc)*x[0-9]+`, "x1"},
		{`(?:abc){0,2}x[0-9]+`, "x1"},
		{`(?:abc|[0-9]{3})`, "123"},
		{`(?:abc|def)[0-9]`, "def1"},
		{`(abc)+[0-9]|z{2}`, "zz"},
	} {
		m := newMatcher(credentialpattern.Rule{ID: "r", Pattern: regexp.MustCompile(tc.pattern)})
		if got := scan([]byte(tc.content), []matcher{m}); len(got) != 1 {
			t.Errorf("%s on %q: %d matches, want 1", tc.pattern, tc.content, len(got))
		}
	}
}

func TestMatchesARuleThatSpansLinesAtItsFirstLine(t *testing.T) {
	t.Parallel()
	path := writeFile(t, t.TempDir(), "key.json", "{\n  "+gcpKeyIDSplit+"\n}\n")

	code, stdout, _ := runWith(t, path)
	if code != 1 || stdout != path+":2: gcp_service_account_key\n" {
		t.Fatalf("exit %d, stdout %q; want 1 and the match at line 2", code, stdout)
	}
}

func TestPassesCleanFilesAndAnEmptyList(t *testing.T) {
	t.Parallel()
	path := writeFile(t, t.TempDir(), "clean.md", "Mentions sk-ant- and ghs_ prefixes, never a token.\n")
	if code, stdout, stderr := runWith(t, path); code != 0 || stdout != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want a clean pass", code, stdout, stderr)
	}
	var out, errOut bytes.Buffer
	if code := run(strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("empty list exit = %d, want 0", code)
	}
}

func TestFailsOnAnUnreadableFile(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := runWith(t, filepath.Join(t.TempDir(), "missing.go"))
	if code != 2 || stdout != "" || !strings.Contains(stderr, "missing.go") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 2 naming the file", code, stdout, stderr)
	}
}
