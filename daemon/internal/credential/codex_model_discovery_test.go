package credential

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/runnerio"
)

//nolint:gosec // G101 false positive: fixture tokens, not credentials.
const (
	codexModelListTestAccessToken = "codex-access-token-0123456789abcdefghijklmnop"
	codexModelListTestIDToken     = "codex-id-token-ZYXWVUTSRQPONMLKJIHGFEDCBA"
)

type codexModelListTestCredential struct {
	mode runnerio.CodexAuthMode
	body []byte
}

type codexModelListTestOutput struct {
	version    []byte
	stdout     []byte
	exitStatus int
}

func decodeCodexModelList(
	out codexModelListTestOutput, credential codexModelListTestCredential,
) (runnerio.ModelReport, error) {
	return DecodeCodexModelReport(out.stdout, out.version, out.exitStatus, credential.mode, credential.body)
}

func codexModelListCredential() codexModelListTestCredential {
	return codexModelListTestCredential{
		mode: runnerio.CodexAuthSubscription,
		body: []byte(`{"tokens":{"id_token":"` + codexModelListTestIDToken + `","access_token":"` + codexModelListTestAccessToken + `","refresh_token":""}}`),
	}
}

var codexModelListTranscript = strings.Join([]string{
	`{"id":1,"result":{"userAgent":"freeside-model-discovery/0.162.1","platformFamily":"unix","platformOs":"linux"}}`,
	`{"method":"remoteControl/status/changed","params":{"status":"disabled"}}`,
	`{"id":3,"result":{"data":[` +
		`{"id":"gpt-6-astra","model":"gpt-6-astra","displayName":"GPT-6 Astra","hidden":false,"isDefault":false,` +
		`"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low","description":"l"}]},` +
		`{"id":"codex-auto","model":"codex-auto","displayName":"Codex Auto","hidden":false,"isDefault":false,` +
		`"defaultReasoningEffort":"medium","supportedReasoningEfforts":[]}` +
		`],"nextCursor":null}}`,
	`{"id":3,"method":"item/tool/requestUserInput","params":{}}`,
	`{"id":2,"result":{"data":[` +
		`{"id":"gpt-6.1-sol","model":"gpt-6.1-sol","displayName":"GPT-6.1 Sol","hidden":false,"isDefault":true,` +
		`"defaultReasoningEffort":"medium","supportedReasoningEfforts":[` +
		`{"reasoningEffort":"low","description":"l"},{"reasoningEffort":"medium","description":"m"},` +
		`{"reasoningEffort":"high","description":"h"},{"reasoningEffort":"xhigh","description":"x"},` +
		`{"reasoningEffort":"max","description":"m"},{"reasoningEffort":"ultra","description":"u"}]}` +
		`],"nextCursor":"1"}}`,
}, "\n") + "\n"

func codexModelListOutput(stdout string, status int) codexModelListTestOutput {
	return codexModelListTestOutput{version: []byte("codex-cli 0.162.1\n"), stdout: []byte(stdout), exitStatus: status}
}

func wantCodexModels() []domain.DiscoveredModel {
	return []domain.DiscoveredModel{
		{ID: "gpt-6.1-sol", DisplayName: "GPT-6.1 Sol", EffortLevels: []string{"low", "medium", "high", "xhigh", "max", "ultra"}},
		{ID: "gpt-6-astra", DisplayName: "GPT-6 Astra", EffortLevels: []string{"low"}},
		{ID: "codex-auto", DisplayName: "Codex Auto", EffortLevels: []string{}},
	}
}

func TestDecodeCodexModelReport(t *testing.T) {
	t.Parallel()
	report, err := decodeCodexModelList(codexModelListOutput(codexModelListTranscript, 0), codexModelListCredential())
	if err != nil {
		t.Fatal(err)
	}
	want := runnerio.ModelReport{CLIBuild: "codex-cli 0.162.1", Models: wantCodexModels()}
	if !reflect.DeepEqual(report, want) {
		t.Fatalf("report = %+v, want %+v", report, want)
	}
	for _, model := range report.Models {
		if model.ResolvedModel != nil {
			t.Fatalf("model %s names a resolved model", model.ID)
		}
	}
}

func TestDecodeCodexModelReportRefusals(t *testing.T) {
	t.Parallel()
	const initialize = `{"id":1,"result":{}}`
	page := func(id, models, cursor string) string {
		return `{"id":` + id + `,"result":{"data":[` + models + `],"nextCursor":` + cursor + `}}`
	}
	model := func(id string) string {
		return `{"id":"` + id + `","model":"` + id + `","displayName":"` + id + `","supportedReasoningEfforts":[]}`
	}
	session := func(lines ...string) codexModelListTestOutput {
		return codexModelListOutput(strings.Join(lines, "\n"), 0)
	}
	one := page("2", model("gpt-6.1-sol"), "null")
	tokenInVersion := session(initialize, one)
	tokenInVersion.version = []byte(codexModelListTestAccessToken + "\n")
	nonzero := session(initialize, one)
	nonzero.exitStatus = 1
	for _, tc := range []struct {
		name string
		out  codexModelListTestOutput
		want error
	}{
		{"no initialize answer", session(one), runnerio.ErrNoModelReport},
		{"only notifications", session(`{"method":"MARKER"}`), runnerio.ErrNoModelReport},
		{"initialize error", session(`{"id":1,"error":{"code":-32600,"message":"MARKER"}}`, one), runnerio.ErrModelReportRefused},
		{"model/list error", session(initialize, `{"id":2,"error":{"code":-32600,"message":"MARKER"}}`), runnerio.ErrModelReportRefused},
		{"initialize without a result", session(`{"id":1}`, one), runnerio.ErrModelReportMalformed},
		{"no page", session(initialize), ErrCodexModelReportIncomplete},
		{
			"missing page", session(initialize, page("2", model("a"), `"1"`), page("4", model("b"), "null")),
			ErrCodexModelReportIncomplete,
		},
		{"last page carries a cursor", session(initialize, page("2", model("a"), `"MARKER"`)), ErrCodexModelReportIncomplete},
		{
			"middle page ends the list", session(initialize, page("2", model("a"), "null"), page("3", model("b"), "null")),
			runnerio.ErrModelReportMalformed,
		},
		{"answered twice", session(initialize, one, one), runnerio.ErrModelReportMalformed},
		{"an id never sent", session(initialize, one, page("99", model("a"), "null")), runnerio.ErrModelReportMalformed},
		{"a string id", session(initialize, one, `{"id":"MARKER","result":{}}`), runnerio.ErrModelReportMalformed},
		{"page without data", session(initialize, `{"id":2,"result":{"nextCursor":null}}`), runnerio.ErrModelReportMalformed},
		{"non-string cursor", session(initialize, page("2", model("a"), "7")), runnerio.ErrModelReportMalformed},
		{"duplicate key", session(initialize, strings.Replace(one, `"id":2`, `"id":2,"id":2`, 1)), runnerio.ErrModelReportMalformed},
		{"not JSON", session("Error: MARKER", initialize, one), runnerio.ErrModelReportMalformed},
		{"duplicate model", session(initialize, page("2", model("MARKER")+","+model("MARKER"), "null")), domain.ErrDuplicate},
		{"duplicate effort", session(initialize, page("2", `{"model":"a","displayName":"a","supportedReasoningEfforts":[`+
			`{"reasoningEffort":"MARKER"},{"reasoningEffort":"MARKER"}]}`, "null")), domain.ErrDuplicate},
		{"empty list", session(initialize, page("2", "", "null")), domain.ErrNoDiscoveredModels},
		{"empty model", session(initialize, page("2", model(""), "null")), domain.ErrEmptyField},
		{"option-like model", session(initialize, page("2", model("--MARKER"), "null")), runnerio.ErrModelReportMalformed},
		{"effort with a space", session(initialize, page("2", `{"model":"a","displayName":"a","supportedReasoningEfforts":[`+
			`{"reasoningEffort":"high MARKER"}]}`, "null")), runnerio.ErrModelReportMalformed},
		{"display name with a newline", session(initialize, page("2",
			`{"model":"a","displayName":"a\nMARKER","supportedReasoningEfforts":[]}`, "null")), runnerio.ErrModelReportMalformed},
		{"nonzero exit", nonzero, runnerio.ErrModelReportRefused},
		{
			"token in a model", session(initialize, page("2", model("x"+codexModelListTestAccessToken[4:20]), "null")),
			runnerio.ErrModelReportCarriesCredential,
		},
		{"token in the version", tokenInVersion, runnerio.ErrModelReportCarriesCredential},
		{"escaped token in a display name", session(initialize, page("2",
			`{"model":"a","displayName":"`+jsonEscaped(codexModelListTestAccessToken)+`","supportedReasoningEfforts":[]}`,
			"null")), runnerio.ErrModelReportCarriesCredential},
		{
			"id token in a model", session(initialize, page("2", model("x"+codexModelListTestIDToken[4:20]), "null")),
			runnerio.ErrModelReportCarriesCredential,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeCodexModelList(tc.out, codexModelListCredential())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), "MARKER") || strings.Contains(err.Error(), codexModelListTestAccessToken[4:20]) {
				t.Fatalf("err %q quotes the CLI's output", err)
			}
		})
	}
}

func TestDecodeCodexModelReportRefusesACredentialWithoutASecret(t *testing.T) {
	t.Parallel()
	credential := codexModelListTestCredential{mode: runnerio.CodexAuthSubscription, body: []byte(`{"tokens":{}}`)}
	if _, err := decodeCodexModelList(codexModelListOutput(codexModelListTranscript, 0), credential); err == nil {
		t.Fatal("decoded under a credential with no access token to scan for")
	}
}

func TestDecodeCodexModelReportRefusesTheAPIKeyOfEitherCredentialMode(t *testing.T) {
	t.Parallel()
	const apiKey = "sk-proj-codexmodellistapikey0123456789abcdef" //nolint:gosec // G101 false positive: a fixture key, not a credential.
	output := codexModelListOutput(strings.Join([]string{
		`{"id":1,"result":{}}`,
		`{"id":2,"result":{"data":[{"model":"x` + apiKey[3:24] + `","displayName":"a","supportedReasoningEfforts":[]}],"nextCursor":null}}`,
	}, "\n"), 0)
	for name, credential := range map[string]codexModelListTestCredential{
		"api key": {mode: runnerio.CodexAuthAPIKey, body: []byte(`{"OPENAI_API_KEY":"` + apiKey + `","tokens":null}`)},
		"subscription with an exchanged key": {mode: runnerio.CodexAuthSubscription, body: []byte(`{"OPENAI_API_KEY":"` + apiKey +
			`","tokens":{"id_token":"` + codexModelListTestIDToken + `","access_token":"` + codexModelListTestAccessToken + `"}}`)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeCodexModelList(output, credential); !errors.Is(err, runnerio.ErrModelReportCarriesCredential) {
				t.Fatalf("err = %v, want the API key refused as a carried credential", err)
			}
		})
	}
	keyless := codexModelListTestCredential{mode: runnerio.CodexAuthAPIKey, body: []byte(`{"OPENAI_API_KEY":null,"tokens":null}`)}
	if _, err := decodeCodexModelList(codexModelListOutput(codexModelListTranscript, 0), keyless); err == nil {
		t.Fatal("decoded under an API key credential with no key to scan for")
	}
}
