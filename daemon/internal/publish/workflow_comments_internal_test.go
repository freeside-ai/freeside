package publish

import "testing"

func TestYAMLCommentRemovalKeepsEveryOtherByte(t *testing.T) {
	t.Parallel()
	input := "# heading\nname: ci \non:\n  push: # trigger\n\n    branches: [main]\t# only main\n" +
		"run: | # script\n  echo 'a # b'\n  # shell note\n\n# after the script\ntitle: \"x # y\" # quoted\n    # trailing note\n"
	want := "name: ci \non:\n  push:\n\n    branches: [main]\n" +
		"run: |\n  echo 'a # b'\n  # shell note\n\ntitle: \"x # y\"\n"
	got, ok := yamlWithoutComments([]byte(input))
	if !ok || string(got) != want {
		t.Fatalf("yamlWithoutComments = %q, %v; want %q, true", got, ok, want)
	}
}

func TestYAMLCommentRemovalKeepsEveryNonCommentChangeInTheEvidence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, before, after string
	}{
		{"hash line in a literal block scalar", "run: |\n  echo a\n  # x\n", "run: |\n  echo a\n  # y\n"},
		{"hash line in a folded block scalar", "msg: >\n  a\n  # x\n", "msg: >\n  a\n  # y\n"},
		{"hash in a single-quoted string", "k: 'a # x'\n", "k: 'a # y'\n"},
		{"hash in a double-quoted string", "k: \"a # x\"\n", "k: \"a # y\"\n"},
		{"hash line in a single-quoted string across lines", "k: 'a\n  # x\n  b'\n", "k: 'a\n  # y\n  b'\n"},
		{"hash line in a double-quoted string across lines", "k: \"a\n  # x\n  b\"\n", "k: \"a\n  # y\n  b\"\n"},
		{"hash with no whitespace before it", "k: a#x\n", "k: a#y\n"},
		{"key renamed", "a: 1 # c\n", "b: 1 # c\n"},
		{"value changed", "a: 1 # c\n", "a: 2 # c\n"},
		{"anchor renamed", "a: &x 1 # c\nb: *x\n", "a: &y 1 # c\nb: *y\n"},
		{"quote style changed", "k: 'v' # c\n", "k: \"v\" # c\n"},
		{"indentation changed", "a:\n  b: 1 # c\n", "a:\n    b: 1 # c\n"},
		{"blank line added", "a: 1 # c\nb: 2\n", "a: 1 # c\n\nb: 2\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if auditedEvidence(tt.before) == auditedEvidence(tt.after) {
				t.Fatalf("a non-comment change left the evidence unchanged:\n%q\n%q", tt.before, tt.after)
			}
		})
	}
}

func TestYAMLCommentRemovalFailsClosedWhenTheParserCannotConfirmIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, content string
	}{
		{"unparsable", "a: [1 # c\n"},
		{"two documents", "a: 1 # c\n---\nb: 2\n"},
		{"no document", "# only a comment\n"},
		{"carriage return", "a: 1 # c\r\n"},
		{"node tree differs after removal", "k: 'a\n  # x\n  b'\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := yamlWithoutComments([]byte(tt.content)); ok {
				t.Fatalf("yamlWithoutComments(%q) = %q, true; want the raw form", tt.content, got)
			}
		})
	}
}

func auditedEvidence(content string) string {
	form, sha, out := auditedEvidenceForm("workflow.yml", "blob", []byte(content))
	return string(form) + "\x00" + sha + "\x00" + string(out)
}
