package projectimage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readNPMFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "npm", name)) //nolint:gosec // G304: test-named fixture under testdata.
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestInstallFailureMatchesOnlyCandidateCausedNPMFailures(t *testing.T) {
	t.Parallel()
	deprecated := readNPMFixture(t, "deprecated-message.txt")
	cases := []struct {
		name    string
		output  []byte
		want    bool
		wantHas []string
	}{
		{
			name: "integrity mismatch through BuildKit", output: readNPMFixture(t, "buildkit-eintegrity.txt"), want: true,
			wantHas: []string{"npm error code EINTEGRITY\nnpm error sha512-", "integrity checksum failed"},
		},
		{
			name: "lockfile out of sync through BuildKit", output: readNPMFixture(t, "buildkit-out-of-sync.txt"), want: true,
			wantHas: []string{
				"npm error code EUSAGE\nnpm error `npm ci` can only install packages",
				"\nnpm error Missing: is-odd@3.0.1 from lock file\nnpm error Missing: is-number@6.0.0 from lock file",
			},
		},
		{name: "connection refused", output: readNPMFixture(t, "econnrefused.txt")},
		{name: "connection reset", output: readNPMFixture(t, "econnreset.txt")},
		{name: "name not found", output: readNPMFixture(t, "enotfound.txt")},
		{name: "temporary name resolution failure", output: readNPMFixture(t, "eai-again.txt")},
		{name: "connect timeout", output: readNPMFixture(t, "etimedout.txt")},
		{name: "fetch timeout", output: readNPMFixture(t, "fetch-timeout.txt")},
		{name: "registry 5xx", output: readNPMFixture(t, "e503.txt")},
		{name: "registry 404", output: readNPMFixture(t, "e404.txt")},
		{name: "no matching version", output: readNPMFixture(t, "etarget.txt")},
		{
			name:   "candidate deprecation text before a network failure",
			output: append(append([]byte{}, deprecated...), readNPMFixture(t, "econnreset.txt")...),
		},
		{
			name: "usage error without the out-of-sync message",
			output: []byte("#7 1.322 npm error code EUSAGE\n#7 1.335 npm error\n" +
				"#7 1.335 npm error Unknown command\n"),
		},
		{name: "empty output", output: nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, ok := installFailure(test.output)
			if ok != test.want {
				t.Fatalf("installFailure matched = %v, want %v (lines %q)", ok, test.want, got)
			}
			if len(got) > maxInstallFailureBytes {
				t.Fatalf("installFailure returned %d bytes, want at most %d", len(got), maxInstallFailureBytes)
			}
			for _, want := range test.wantHas {
				if !strings.Contains(got, want) {
					t.Fatalf("installFailure lines = %q, want them to contain %q", got, want)
				}
			}
			if strings.Contains(got, "#7") || strings.Contains(got, "Clean install a project") {
				t.Fatalf("installFailure lines = %q, want npm's lines without BuildKit prefixes or npm ci's help", got)
			}
		})
	}
}

func TestInstallFailureBoundsLongEntryLists(t *testing.T) {
	t.Parallel()
	output := "npm error code EUSAGE\nnpm error\n" + npmOutOfSync + " Please update your lock file.\n"
	for range 50 {
		output += "npm error Missing: some-long-package-name@1.2.3 from lock file\n"
	}
	got, ok := installFailure([]byte(output))
	if !ok {
		t.Fatal("installFailure did not match an out-of-sync lockfile with many entries")
	}
	if len(got) > maxInstallFailureBytes || !strings.HasSuffix(got, "from lock file") {
		t.Fatalf("installFailure returned %d bytes ending %q, want whole lines within %d bytes",
			len(got), got[max(0, len(got)-20):], maxInstallFailureBytes)
	}
}

func readGoFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "go", name)) //nolint:gosec // G304: test-named fixture under testdata.
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func buildKitPrefixed(output []byte) []byte {
	var prefixed strings.Builder
	for line := range strings.Lines(string(output)) {
		prefixed.WriteString("#12 3.141 " + line)
	}
	return []byte(prefixed.String())
}

func TestInstallFailureMatchesOnlyCandidateCausedGoFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		output  []byte
		want    bool
		wantHas []string
	}{
		{
			name: "module checksum mismatch", output: readGoFixture(t, "checksum-mismatch.txt"), want: true,
			wantHas: []string{
				"verifying github.com/google/uuid@v1.6.0: checksum mismatch\n\tdownloaded: h1:",
				"\n\tgo.sum:     h1:AAAA",
			},
		},
		{
			name: "go.mod checksum mismatch through BuildKit", want: true,
			output:  buildKitPrefixed(readGoFixture(t, "gomod-checksum-mismatch.txt")),
			wantHas: []string{"verifying github.com/google/uuid@v1.6.0/go.mod: checksum mismatch"},
		},
		{
			name: "version the proxy does not serve", output: readGoFixture(t, "proxy-404.txt"), want: true,
			wantHas: []string{
				"reading https://proxy.golang.org/github.com/google/uuid/@v/v1.99.0.mod: 404 Not Found",
				"\n\tserver response: not found:",
			},
		},
		{
			name: "version the proxy has dropped through BuildKit", want: true,
			output:  buildKitPrefixed(readGoFixture(t, "proxy-410.txt")),
			wantHas: []string{": 410 Gone"},
		},
		{
			name: "dependency's requirement the proxy does not serve", want: true,
			output: buildKitPrefixed(readGoFixture(t, "proxy-404-requires.txt")),
			wantHas: []string{
				"go: rsc.io/quote@v1.5.2 requires\n\trsc.io/sampler@v1.3.0 (replaced by rsc.io/sampler@v1.99.0): reading",
				"\n\tserver response: not found:",
			},
		},
		{
			name: "replacement the proxy does not serve", output: readGoFixture(t, "proxy-404-replaced.txt"), want: true,
			wantHas: []string{"go: rsc.io/quote@v1.5.2 (replaced by rsc.io/quote@v1.5.99): reading"},
		},
		{
			name: "go.mod version the proxy does not resolve", output: readGoFixture(t, "invalid-version.txt"), want: true,
			wantHas: []string{"go: errors parsing go.mod:\ngo.mod:5: require rsc.io/quote: version \"v1.5.2-01\" invalid"},
		},
		{
			name: "go.mod Go cannot parse", output: buildKitPrefixed(readGoFixture(t, "godebug-usage.txt")), want: true,
			wantHas: []string{"go: errors parsing go.mod:\ngo.mod:7: usage: godebug key=value"},
		},
		{
			name: "go.mod Go cannot load", output: readGoFixture(t, "godebug-unknown.txt"), want: true,
			wantHas: []string{"go: error loading go.mod:\ngo.mod:7: unknown godebug \"nosuchkey\""},
		},
		{
			name: "go.mod setting a removed godebug to its old value", want: true,
			output:  buildKitPrefixed(readGoFixture(t, "godebug-removed.txt")),
			wantHas: []string{"go: error loading go.mod:\ngo.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\""},
		},
		{
			name: "removed godebug beside an unknown one", want: true,
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\" (https://go.dev/doc/godebug#go-127)\n" +
				"go.mod:8: unknown godebug \"nosuchkey\"\n"),
			wantHas: []string{"go.mod:8: unknown godebug"},
		},
		{
			name: "removed godebug beside a failed query",
			output: []byte("go: errors parsing go.mod:\n" +
				"go.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\" (https://go.dev/doc/godebug#go-127)\n" +
				"go.mod:9: retract example.com/g3: version \"banana\" invalid: Get " +
				"\"https://proxy.golang.org/example.com/g3/@v/banana.info\": proxyconnect tcp: " +
				"dial tcp: lookup no-such-host.invalid: no such host\n"),
		},
		{
			name: "godebug documentation link on another host",
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\" (https://go.dev.example.test/doc/godebug#go-127)\n"),
		},
		{
			name: "godebug documentation link with trailing text",
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\" (https://go.dev/doc/godebug#go-127): " +
				"Get \"https://proxy.golang.org/x\": EOF\n"),
		},
		{
			name: "earlier Go's removed godebug wording",
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: use of removed godebug \"x509sha1\", see https://go.dev/doc/godebug#go-124\n"),
		},
		{
			name: "godebug documentation link after other text",
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: retract example.com/g3: Get \"https://proxy.golang.org/x\": EOF; " +
				"go.mod:7: removed GODEBUG \"tlsrsakex\" set to old value \"1\" (https://go.dev/doc/godebug#go-127)\n"),
		},
		{
			name: "godebug setting holding a quote and a URL",
			output: []byte("go: error loading go.mod:\n" +
				"go.mod:7: removed GODEBUG \"x\" (https://proxy.golang.org/x) y\" set to old value \"1\" " +
				"(https://go.dev/doc/godebug#go-127)\n"),
		},
		{
			name: "godebug documentation link quoted inside another error",
			output: []byte("go: errors parsing go.mod:\n" +
				"go.mod:7: retract example.com/g3: version \"removed GODEBUG \\\"x\\\" set to old value \\\"1\\\" " +
				"(https://go.dev/doc/godebug#go-127)\" invalid: Get \"https://proxy.golang.org/x\": EOF\n"),
		},
		{
			name:   "go.mod query the build proxy could not answer",
			output: readGoFixture(t, "retract-query-no-such-host.txt"),
		},
		{
			name: "indented 404 heading no requires chain",
			output: []byte("go: something else\n\texample.test/a@v1.0.0: reading " +
				"https://proxy.golang.org/example.test/a/@v/v1.0.0.mod: 404 Not Found\n"),
		},
		{name: "build proxy refused", output: readGoFixture(t, "proxyconnect-refused.txt")},
		{name: "build proxy not resolved", output: readGoFixture(t, "proxy-no-such-host.txt")},
		{
			name: "checksum database mismatch",
			output: []byte("go: github.com/google/uuid@v1.6.0: verifying module: checksum mismatch\n" +
				"\tdownloaded: h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n" +
				"\tsum.golang.org: h1:AAAAJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n"),
		},
		{
			name: "404 from another host",
			output: []byte("go: example.test/a@v1.0.0: reading " +
				"https://proxy.golang.org.example.test/example.test/a/@v/v1.0.0.mod: 404 Not Found\n"),
		},
		{
			name:   "server error from the proxy",
			output: []byte("go: example.test/a@v1.0.0: reading https://proxy.golang.org/example.test/a/@v/v1.0.0.mod: 502 Bad Gateway\n"),
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, ok := installFailure(test.output)
			if ok != test.want {
				t.Fatalf("installFailure matched = %v, want %v (lines %q)", ok, test.want, got)
			}
			if len(got) > maxInstallFailureBytes {
				t.Fatalf("installFailure returned %d bytes, want at most %d", len(got), maxInstallFailureBytes)
			}
			for _, want := range test.wantHas {
				if !strings.Contains(got, want) {
					t.Fatalf("installFailure lines = %q, want them to contain %q", got, want)
				}
			}
			if strings.Contains(got, "#12") || strings.Contains(got, "SECURITY ERROR") {
				t.Fatalf("installFailure lines = %q, want Go's lines without BuildKit prefixes or the advice", got)
			}
		})
	}
}
