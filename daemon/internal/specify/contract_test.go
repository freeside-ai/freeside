package specify_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/golden"
	"github.com/freeside-ai/freeside/daemon/internal/specify"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

func TestSpecificationTitle(t *testing.T) {
	out, err := specify.DecodeOutput([]byte(`{"specification":{"title":"  Bound requests  ","summary":"Summary","body":"# Bound requests\n\nCap each request.","addressals":[]}}`))
	if err != nil || out.Specification == nil || out.Specification.Title == nil || *out.Specification.Title != "Bound requests" {
		t.Fatalf("title decode = %+v, %v", out, err)
	}
	for _, title := range []string{"", " untrimmed ", "two\nlines", "two\rlines", "\xff", strings.Repeat("x", 4<<10+1)} {
		out.Specification.Title = &title
		if err := out.Validate(); !errors.Is(err, specify.ErrInvalidOutput) {
			t.Fatalf("invalid title accepted: %q, %v", title, err)
		}
	}
	long := strings.Repeat("界", 61)
	out.Specification.Title = &long
	if _, err := specify.EncodeOutput(out); err != nil {
		t.Fatalf("long title rejected the entire specification: %v", err)
	}
}

func TestOutputGolden(t *testing.T) {
	out := specify.Output{Specification: &specify.Specification{
		Summary: "Add the missing lifecycle gate.",
		Body:    "# Objective\n\nRequire approval before implementation.",
		Addressals: []specify.Addressal{{
			CommentID: "request-refusal-tests", Response: "Added refusal tests.",
		}},
	}}
	body, err := specify.EncodeOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	var indented []byte
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	indented, err = json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "output", append(indented, '\n'))
}

func TestSpecificationBodyNeedsContentBelowHeadings(t *testing.T) {
	refused := []string{
		`{"specification":{"summary":"s","body":"# T","addressals":[]}}`,
		`{"specification":{"summary":"s","body":"## Change\n\n## Acceptance","addressals":[]}}`,
		`{"specification":{"summary":"s","body":"#\n######  Deep","addressals":[]}}`,
	}
	for _, payload := range refused {
		_, err := specify.DecodeOutput([]byte(payload))
		if !errors.Is(err, specify.ErrInvalidOutput) || !strings.Contains(err.Error(), "no content below its headings") {
			t.Fatalf("DecodeOutput(%s) error = %v, want heading-only refusal", payload, err)
		}
	}
	accepted := []string{
		"#hashtag",
		"####### Seven hashes is not a heading",
		"# Bound request bodies\n\n" +
			"## Behavior\n\nThe handler refuses a body over 1 MiB with 413.\n\n" +
			"## Acceptance Criteria\n\n- A 1 MiB body is accepted.\n- A larger body gets 413.\n\n" +
			"## Replan Triggers\n\n- The limit must vary per route.",
	}
	for _, body := range accepted {
		quoted, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload := `{"specification":{"summary":"s","body":` + string(quoted) + `,"addressals":[]}}`
		if _, err := specify.DecodeOutput([]byte(payload)); err != nil {
			t.Fatalf("DecodeOutput(%s) = %v, want accepted", payload, err)
		}
	}
	placeholder := specify.Output{Specification: &specify.Specification{
		Summary: "s", Body: "# T", Addressals: []specify.Addressal{},
	}}
	if _, err := specify.EncodeOutput(placeholder); !errors.Is(err, specify.ErrInvalidOutput) {
		t.Fatalf("EncodeOutput(placeholder) error = %v, want ErrInvalidOutput", err)
	}
}

func TestOutputJSONSchemaMirrorsOutput(t *testing.T) {
	if strings.ContainsAny(specify.OutputJSONSchema, "\n\r") {
		t.Fatal("schema carries a line break")
	}
	var schema map[string]any
	if err := json.Unmarshal([]byte(specify.OutputJSONSchema), &schema); err != nil {
		t.Fatalf("schema does not parse: %v", err)
	}
	assertSchemaMirrors(t, "$", schema, reflect.TypeFor[specify.Output]())
}

func assertSchemaMirrors(t *testing.T, at string, node map[string]any, typ reflect.Type) {
	t.Helper()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Slice:
		items, ok := node["items"].(map[string]any)
		if !schemaAllowsType(node, "array") || !ok {
			t.Fatalf("%s: %s needs an array schema with items, got %v", at, typ, node)
		}
		assertSchemaMirrors(t, at+"[]", items, typ.Elem())
	case reflect.Struct:
		properties, ok := node["properties"].(map[string]any)
		if !schemaAllowsType(node, "object") || !ok || node["additionalProperties"] != false {
			t.Fatalf("%s: %s needs a closed object schema, got %v", at, typ, node)
		}
		tags := map[string]reflect.Type{}
		for field := range typ.Fields() {
			tags[strings.Split(field.Tag.Get("json"), ",")[0]] = field.Type
		}
		if len(tags) != len(properties) {
			t.Fatalf("%s: schema names %d properties, %s has %d fields", at, len(properties), typ, len(tags))
		}
		for name, fieldType := range tags {
			property, ok := properties[name].(map[string]any)
			if !ok {
				t.Fatalf("%s: schema lacks %s's field %q", at, typ, name)
			}
			assertSchemaMirrors(t, at+"."+name, property, fieldType)
		}
		required, _ := node["required"].([]any)
		for _, name := range required {
			if _, ok := tags[name.(string)]; !ok {
				t.Fatalf("%s: required %v is not a field of %s", at, name, typ)
			}
		}
	case reflect.String:
		if !schemaAllowsType(node, "string") {
			t.Fatalf("%s: string field needs a string schema, got %v", at, node)
		}
	default:
		t.Fatalf("%s: no schema rule for kind %s", at, typ.Kind())
	}
}

func schemaAllowsType(node map[string]any, want string) bool {
	switch typ := node["type"].(type) {
	case string:
		return typ == want
	case []any:
		for _, member := range typ {
			if member == want {
				return true
			}
		}
	}
	return false
}

func TestDecodeOutputStrictAndExclusive(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{"fetch", `{"fetch_requests":[{"url":"https://example.com/a","purpose":"confirm behavior"}],"specification":null}`, nil},
		{"reply", `{"fetch_requests":[],"specification":null,"reply":"The approval remains open."}`, nil},
		{"unknown", `{"fetch_requests":[],"specification":null,"extra":true}`, specify.ErrInvalidOutput},
		{"trailing", `{"fetch_requests":[],"specification":null}{}`, strictjson.ErrTrailingData},
		{"neither", `{"fetch_requests":[],"specification":null}`, specify.ErrInvalidOutput},
		{"both", `{"fetch_requests":[{"url":"https://example.com","purpose":"research"}],"specification":{"summary":"s","body":"b","addressals":[]}}`, specify.ErrInvalidOutput},
		{"reply and spec", `{"fetch_requests":[],"specification":{"summary":"s","body":"b","addressals":[]},"reply":"answer"}`, specify.ErrInvalidOutput},
		{"duplicate", `{"fetch_requests":[{"url":"https://example.com","purpose":"one"},{"url":"https://example.com","purpose":"two"}],"specification":null}`, specify.ErrInvalidOutput},
		{"decisions", `{"fetch_requests":[],"specification":null,"reply":null,"decisions":` + decisionsJSON(1) + `}`, nil},
		{"decisions and fetch", `{"fetch_requests":[{"url":"https://example.com","purpose":"research"}],"specification":null,"reply":null,"decisions":` + decisionsJSON(1) + `}`, specify.ErrInvalidOutput},
		{"decisions and spec", `{"fetch_requests":[],"specification":{"summary":"s","body":"b","addressals":[]},"reply":null,"decisions":` + decisionsJSON(1) + `}`, specify.ErrInvalidOutput},
		{"decisions and reply", `{"fetch_requests":[],"specification":null,"reply":"answer","decisions":` + decisionsJSON(1) + `}`, specify.ErrInvalidOutput},
		{"empty decisions", `{"fetch_requests":[],"specification":null,"reply":null,"decisions":[]}`, specify.ErrInvalidOutput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := specify.DecodeOutput([]byte(tc.body))
			if tc.want == nil && err != nil {
				t.Fatal(err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) &&
				(tc.name != "unknown" || !strings.Contains(err.Error(), "unknown object member name")) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDecodeTranscriptRefusesCommentKeyedAddressals(t *testing.T) {
	output := `{"fetch_requests":[],"specification":{"summary":"Revised.","body":"# Specification\n\nBound the request body.","addressals":[{"comment":"Bound the request.","response":"Added a 1 MiB limit."}]},"reply":null}`
	transcript := `{"type":"result","subtype":"success","is_error":false,"result":` +
		strconv.Quote(output) + "}\n"
	if _, err := specify.DecodeTranscript(strings.NewReader(transcript)); err == nil ||
		!strings.Contains(err.Error(), "unknown object member name") {
		t.Fatalf("comment-keyed addressal error = %v, want unknown member refusal", err)
	}
}

func TestOutputRejectsCardinalityAndPresentationOverflow(t *testing.T) {
	requests := make([]specify.FetchRequest, specify.MaxFetchRequests+1)
	for i := range requests {
		requests[i] = specify.FetchRequest{URL: "https://example.com/" + strings.Repeat("x", i+1), Purpose: "test"}
	}
	if err := (specify.Output{FetchRequests: requests}).Validate(); !errors.Is(err, specify.ErrInvalidOutput) {
		t.Fatalf("fetch cardinality error = %v", err)
	}
	if err := (specify.Output{Specification: &specify.Specification{
		Summary: strings.Repeat("s", specify.MaxSummaryBytes+1), Body: "body",
		Addressals: []specify.Addressal{},
	}}).Validate(); !errors.Is(err, specify.ErrInvalidOutput) {
		t.Fatalf("summary bound error = %v", err)
	}
	reply := strings.Repeat("r", specify.MaxReplyBytes+1)
	if err := (specify.Output{Reply: &reply}).Validate(); !errors.Is(err, specify.ErrInvalidOutput) {
		t.Fatalf("reply bound error = %v", err)
	}
	addressals := make([]specify.Addressal, specify.MaxAddressals)
	for i := range addressals {
		addressals[i] = specify.Addressal{
			CommentID: strings.Repeat("c", specify.MaxAddressalTextBytes),
			Response:  strings.Repeat("r", specify.MaxAddressalTextBytes),
		}
	}
	if _, err := specify.EncodeOutput(specify.Output{Specification: &specify.Specification{
		Summary: strings.Repeat("s", specify.MaxSummaryBytes),
		Body:    strings.Repeat("b", 64<<10), Addressals: addressals,
	}}); !errors.Is(err, specify.ErrInvalidOutput) {
		t.Fatalf("aggregate output bound error = %v, want ErrInvalidOutput", err)
	}
}

func decisionFixture() domain.Decision {
	return domain.Decision{
		Question:    "Which retention period applies to exported logs?",
		WhyBlocking: "The specification cannot fix the schema without it.",
		Options: []domain.DecisionOption{
			{Label: "30 days", Tradeoffs: "Cheaper storage, shorter audit window."},
			{Label: "1 year", Tradeoffs: "Longer audit window, higher storage cost."},
		},
		Recommendation: "30 days",
	}
}

func decisionsJSON(count int) string {
	decisions := make([]domain.Decision, count)
	for i := range decisions {
		decisions[i] = decisionFixture()
	}
	body, err := json.Marshal(decisions)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func TestOutputNeedsDecisionGolden(t *testing.T) {
	body, err := specify.EncodeOutput(specify.Output{Decisions: []domain.Decision{decisionFixture()}})
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "output_needs_decision", append(indented, '\n'))
}

func TestDecodeOutputNeedsDecisionLimits(t *testing.T) {
	withOptions := func(n int) domain.Decision {
		d := decisionFixture()
		d.Options = nil
		for i := range n {
			d.Options = append(d.Options, domain.DecisionOption{
				Label: strings.Repeat("x", i+1), Tradeoffs: "tradeoffs",
			})
		}
		d.Recommendation = "x"
		return d
	}
	noMatch := decisionFixture()
	noMatch.Recommendation = "never"
	over := decisionFixture()
	over.Question = strings.Repeat("q", domain.MaxDecisionTextBytes+1)

	for _, tc := range []struct {
		name      string
		decisions []domain.Decision
	}{
		{"nine decisions", make([]domain.Decision, domain.MaxDecisionsPerResult+1)},
		{"one option", []domain.Decision{withOptions(1)}},
		{"recommendation matches no option", []domain.Decision{noMatch}},
		{"text over 4 KiB", []domain.Decision{over}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for i := range tc.decisions {
				if tc.decisions[i].Question == "" {
					tc.decisions[i] = decisionFixture()
				}
			}
			body, err := json.Marshal(specify.Output{Decisions: tc.decisions})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := specify.DecodeOutput(body); !errors.Is(err, specify.ErrInvalidOutput) || !errors.Is(err, domain.ErrDecisionInvalid) {
				t.Fatalf("DecodeOutput() = %v, want ErrInvalidOutput wrapping ErrDecisionInvalid", err)
			}
		})
	}
}
