package landreadiness

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

type vector struct {
	name, input, output string
	status              int
}

func vectors(t *testing.T) []vector {
	t.Helper()
	if !verified() {
		t.Fatal("release pin")
	}
	files := map[string]string{"LICENSE": "sha256:2003829cf643d61b00a76088dd31bb11b8029546f24c56b39fd492adb9281483", "export/manifest.tsv": manifestID, "export/evaluators/readiness.awk": string(Program)}
	var facts strings.Builder
	var cases []vector
	for line := range strings.SplitSeq(string(manifest), "\n") {
		row := strings.Split(line, "\t")
		switch row[0] {
		case "fact":
			facts.WriteString(line + "\n")
		case "vector":
			files[row[4]], files[row[6]] = row[5], row[7]
			status, err := strconv.Atoi(row[3])
			if err != nil {
				t.Fatal(err)
			}
			cases = append(cases, vector{row[1], row[4], row[6], status})
		}
	}
	if len(cases) != 38 || contentaddr.Sum([]byte(facts.String())) != string(Schema) {
		t.Fatal("manifest drift")
	}
	const root = "testdata/release"
	data := map[string]string{}
	release, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release.Close() }()
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(path, root+"/")
		if info.IsDir() && (path == root || name == "export" || name == "export/evaluators" || name == "export/vectors") {
			return nil
		}
		if !info.Mode().IsRegular() || info.Mode()&0o111 != 0 || info.Sys().(*syscall.Stat_t).Nlink != 1 || files[name] == "" {
			t.Fatalf("unexpected entry %s", name)
		}
		b, err := release.ReadFile(name)
		if err != nil || contentaddr.Sum(b) != files[name] {
			t.Fatalf("bad release file %s", name)
		}
		data[name] = string(b)
		return nil
	})
	if err != nil || len(files) != len(data) {
		t.Fatal("incomplete release", err)
	}
	for i, v := range cases {
		cases[i].input = data[v.input]
		cases[i].output = data[v.output]
	}
	return cases
}

func TestRelease(t *testing.T) {
	t.Parallel()
	for _, v := range vectors(t) {
		if _, err := parse(v.output, v.status); err != nil {
			t.Errorf("rejected %s", v.name)
		}
		if _, err := parse(v.output, 3-v.status); err == nil {
			t.Errorf("status mismatch %s", v.name)
		}
	}
}
