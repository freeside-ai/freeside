package publish

import (
	"bytes"
	"path"

	"gopkg.in/yaml.v3"
)

type auditedForm string

const (
	auditedFormYAMLCommentsRemoved auditedForm = "yaml_comments_removed"
	auditedFormRaw                 auditedForm = "raw"
)

func auditedEvidenceForm(filePath, blobSHA string, content []byte) (auditedForm, string, []byte) {
	if ext := path.Ext(filePath); ext == ".yml" || ext == ".yaml" {
		if stripped, ok := yamlWithoutComments(content); ok {
			return auditedFormYAMLCommentsRemoved, "", stripped
		}
	}
	return auditedFormRaw, blobSHA, content
}

func yamlWithoutComments(content []byte) ([]byte, bool) {
	if bytes.IndexByte(content, '\r') >= 0 {
		return nil, false
	}
	candidate := removeYAMLCommentCandidates(content)
	var original, stripped yaml.Node
	if decodeOneYAML(content, &original) != nil || decodeOneYAML(candidate, &stripped) != nil {
		return nil, false
	}
	if !sameYAMLTree(&original, &stripped) {
		return nil, false
	}
	return candidate, true
}

func removeYAMLCommentCandidates(content []byte) []byte {
	out := make([]byte, 0, len(content))
	blockScalarHeaderIndent := -1
	for _, line := range bytes.SplitAfter(content, []byte("\n")) {
		body := bytes.TrimSuffix(line, []byte("\n"))
		if blockScalarHeaderIndent >= 0 {
			if isBlankYAMLLine(body) || yamlIndent(body) > blockScalarHeaderIndent {
				out = append(out, line...)
				continue
			}
			blockScalarHeaderIndent = -1
		}
		kept := body
		if start := yamlCommentStart(body); start >= 0 {
			kept = bytes.TrimRight(body[:start], " \t")
			if len(kept) == 0 {
				continue
			}
			out = append(out, kept...)
			out = append(out, line[len(body):]...)
		} else {
			out = append(out, line...)
		}
		if opensBlockScalar(kept) {
			blockScalarHeaderIndent = yamlIndent(body)
		}
	}
	return out
}

func yamlCommentStart(line []byte) int {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '"' && c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return i
		}
	}
	return -1
}

func opensBlockScalar(content []byte) bool {
	content = bytes.TrimRight(content, " \t")
	token := content[bytes.LastIndexAny(content, " \t")+1:]
	if len(token) == 0 || (token[0] != '|' && token[0] != '>') {
		return false
	}
	for _, c := range token[1:] {
		if c != '+' && c != '-' && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func isBlankYAMLLine(line []byte) bool {
	return len(bytes.Trim(line, " \t")) == 0
}

func yamlIndent(line []byte) int {
	return len(line) - len(bytes.TrimLeft(line, " "))
}

func sameYAMLTree(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Style != b.Style || a.Tag != b.Tag || a.Anchor != b.Anchor ||
		a.Value != b.Value || a.Column != b.Column || len(a.Content) != len(b.Content) {
		return false
	}
	if (a.Alias == nil) != (b.Alias == nil) || (a.Alias != nil && a.Alias.Anchor != b.Alias.Anchor) {
		return false
	}
	for i := range a.Content {
		if !sameYAMLTree(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}
