package skillguidance

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

const (
	Manifest = "export/manifest.tsv"
	MaxFile  = 1 << 20
	MaxFiles = 512
)

var (
	ErrInvalid = errors.New("invalid or incompatible guidance export")
	identifier = regexp.MustCompile("^[a-z][a-z0-9-]*$")
	version    = regexp.MustCompile("^[1-9][0-9]{0,8}$")
	fileName   = regexp.MustCompile("^[a-zA-Z0-9._/-]+$")
	forbidden  = regexp.MustCompile("(?im)```|~~~|\\t|    |<|@|://|www\\.|^ *\\[[^\\n]*\\]:")
	link       = regexp.MustCompile(`\[[^\[\]\n]*\]\(([a-zA-Z0-9._/-]+)\)`)
)

type (
	file     struct{ channel, digest string }
	document struct {
		Path string `json:"path"`
		Text string `json:"text"`
	}
	manifest struct {
		files   map[string]file
		records map[string]map[string][]string
		order   []string
	}
)

func validPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || !fileName.MatchString(name) {
		return false
	}
	for segment := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(segment, "-") || strings.HasSuffix(segment, ".") || strings.EqualFold(segment, ".git") {
			return false
		}
	}
	return true
}

func (m *manifest) add(name, channel, digest string) error {
	if !validPath(name) || (channel == "view") == strings.HasPrefix(name, "export/") || (channel != "view" && !contentaddr.Valid(digest)) {
		return ErrInvalid
	}
	f := file{channel, digest}
	if old, ok := m.files[name]; ok && (old != f || channel == "evaluator" || channel == "guidance") {
		return ErrInvalid
	}
	m.files[name] = f
	return nil
}

func parse(role domain.AutomationRole, data []byte) (manifest, domain.Digest, error) {
	m := manifest{files: map[string]file{Manifest: {"manifest", contentaddr.Sum(data)}}, records: map[string]map[string][]string{}}
	single := map[string]string{"contract": "1", "compatibility": "1", "source": "freeasinbird/free-skills", "license": "CC-BY-SA-4.0", "skill": string(role)}
	sizes := map[string]int{"guidance": 4, "view": 4, "fact": 3, "operation": 3, "evaluator": 6, "vector": 8}
	if len(data) > MaxFile || !bytes.HasSuffix(data, []byte("\n")) {
		return m, "", ErrInvalid
	}
	var policy strings.Builder
	for line := range strings.SplitSeq(string(data[:len(data)-1]), "\n") {
		fields := strings.Split(line, "\t")
		for _, s := range fields {
			if s == "" || strings.IndexFunc(s, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
				return m, "", ErrInvalid
			}
		}
		k := fields[0]
		if value, ok := single[k]; ok {
			if len(fields) != 2 || fields[1] != value {
				return m, "", ErrInvalid
			}
			delete(single, k)
		} else {
			if len(fields) != sizes[k] || !identifier.MatchString(fields[1]) || m.records[k][fields[1]] != nil {
				return m, "", ErrInvalid
			}
			if m.records[k] == nil {
				m.records[k] = map[string][]string{}
			}
			m.records[k][fields[1]] = fields
			switch k {
			case "guidance":
				if m.add(fields[2], k, fields[3]) != nil {
					return m, "", ErrInvalid
				}
				m.order = append(m.order, fields[1])
				line = strings.Join(fields[:3], "\t")
			case "view":
				if fields[2] != "SKILL.md" || m.add(fields[2], k, "") != nil {
					return m, "", ErrInvalid
				}
			case "evaluator":
				if !version.MatchString(fields[2]) || m.add(fields[3], k, fields[4]) != nil {
					return m, "", ErrInvalid
				}
			case "vector":
				if (fields[3] != "0" && fields[3] != "3") || m.add(fields[4], "facts", fields[5]) != nil || m.add(fields[6], "output", fields[7]) != nil {
					return m, "", ErrInvalid
				}
			}
		}
		policy.WriteString(line + "\n")
	}
	if len(single) > 0 || len(m.files) > MaxFiles {
		return m, "", ErrInvalid
	}
	for k := range sizes {
		if k != "view" && len(m.records[k]) == 0 {
			return m, "", ErrInvalid
		}
	}
	names := map[string]bool{}
	for name := range m.files {
		lower := strings.ToLower(name)
		if names[lower] {
			return m, "", ErrInvalid
		}
		names[lower] = true
	}
	for _, v := range m.records["view"] {
		if m.records["guidance"][v[3]] == nil {
			return m, "", ErrInvalid
		}
	}
	coverage := map[string]bool{}
	for _, v := range m.records["vector"] {
		if m.records["evaluator"][v[2]] == nil {
			return m, "", ErrInvalid
		}
		coverage[v[2]+":"+v[3]] = true
	}
	for id, e := range m.records["evaluator"] {
		if !coverage[id+":0"] || !coverage[id+":3"] {
			return m, "", ErrInvalid
		}
		seen := map[string]bool{}
		for fact := range strings.SplitSeq(e[5], ",") {
			if seen[fact] || m.records["fact"][fact] == nil {
				return m, "", ErrInvalid
			}
			seen[fact] = true
		}
	}
	return m, domain.Digest(contentaddr.Sum([]byte(policy.String()))), nil
}

func Integration(role domain.AutomationRole, data []byte) (domain.Digest, error) {
	_, id, err := parse(role, data)
	return id, err
}

func (p Policy) Paths(data []byte) ([]string, error) {
	m, id, err := parse(p.Holder.Scope.Role, data)
	if err != nil || id != p.Integration {
		return nil, ErrInvalid
	}
	paths := make([]string, 0, len(m.files))
	for name := range m.files {
		paths = append(paths, name)
	}
	return paths, nil
}

func validText(data []byte) bool {
	return len(data) <= MaxFile && utf8.Valid(data) && (len(data) == 0 || data[len(data)-1] == '\n') && bytes.IndexFunc(data, func(r rune) bool { return unicode.IsControl(r) && r != '\t' && r != '\n' }) < 0
}

func (m manifest) guidance(name, text string) bool {
	if strings.TrimSpace(text) == "" || forbidden.MatchString(text) {
		return false
	}
	for _, match := range link.FindAllStringSubmatch(text, -1) {
		if !validPath(match[1]) || m.files[path.Join(path.Dir(name), match[1])].channel != "guidance" {
			return false
		}
	}
	return !strings.ContainsAny(link.ReplaceAllString(text, ""), "[]")
}

func (m manifest) vector(v []string, files map[string][]byte) bool {
	facts, out := string(files[v[4]]), string(files[v[6]])
	if strings.Count(facts, "\n") > 1000 || strings.Count(out, "\n") > 1000 {
		return false
	}
	if v[3] == "3" {
		return out == "decision\tinvalid-facts\n"
	}
	required := map[string]bool{}
	for key := range strings.SplitSeq(m.records["evaluator"][v[2]][5], ",") {
		required[key] = true
	}
	for n, body := range []string{facts, out} {
		for i, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
			key, value, ok := strings.Cut(line, "\t")
			if !ok || !identifier.MatchString(key) || strings.Contains(value, "\t") {
				return false
			}
			for j := 0; j < len(value); j++ {
				if value[j] == '\\' {
					j++
					if j == len(value) || !strings.ContainsRune("tnr\\", rune(value[j])) {
						return false
					}
				}
			}
			if n == 0 {
				if !required[key] {
					return false
				}
				delete(required, key)
			} else if (i == 0) != (key == "decision") || (key == "operation" && m.records["operation"][value] == nil) {
				return false
			}
		}
	}
	return len(required) == 0
}

func (p Policy) verifyFiles(files map[string][]byte) ([]byte, error) {
	m, id, err := parse(p.Holder.Scope.Role, files[Manifest])
	if err != nil || id != p.Integration || len(m.files) != len(files) {
		return nil, ErrInvalid
	}
	for name, f := range m.files {
		data, ok := files[name]
		if !ok || !validText(data) || (f.digest != "" && contentaddr.Sum(data) != f.digest) {
			return nil, ErrInvalid
		}
		if f.channel == "evaluator" && (len(data) == 0 || bytes.IndexFunc(data, func(r rune) bool { return r > 126 }) >= 0) {
			return nil, ErrInvalid
		}
	}
	for _, v := range m.records["vector"] {
		if !m.vector(v, files) {
			return nil, ErrInvalid
		}
	}
	for id, v := range m.records["view"] {
		view := "\n" + string(files[v[2]])
		begin, end := "<!-- behavior-export:begin "+id+" -->", "<!-- behavior-export:end "+id+" -->"
		text := string(files[m.records["guidance"][v[3]][2]])
		if strings.Count(view, begin) != 1 || strings.Count(view, end) != 1 || !strings.Contains(view, "\n"+begin+"\n\n"+text+"\n"+end+"\n") {
			return nil, ErrInvalid
		}
	}
	var docs []document
	for _, id := range m.order {
		name := m.records["guidance"][id][2]
		text := string(files[name])
		if !m.guidance(name, text) {
			return nil, ErrInvalid
		}
		docs = append(docs, document{name, text})
	}
	return json.Marshal(docs)
}
