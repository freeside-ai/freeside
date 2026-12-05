package signet

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWireTypesCarryExactlyTheirOpenAPISchemaProperties(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string       `yaml:"required"`
				Properties map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(body, &document); err != nil {
		t.Fatal(err)
	}
	for schema, value := range map[string]any{
		"AttachmentReceipt": attachmentReceipt{},
		"DeviceSnapshot":    DeviceSnapshot{},
		"DeviceListEntry":   DeviceListEntry{},
		"PairingGrant":      PairingGrant{},
		"PairingFacts":      PairingFacts{},
	} {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			spec, ok := document.Components.Schemas[schema]
			if !ok {
				t.Fatalf("api/openapi.yaml has no %s schema", schema)
			}
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			got := slices.Sorted(maps.Keys(fields))
			want := slices.Sorted(maps.Keys(spec.Properties))
			if !slices.Equal(got, want) {
				t.Errorf("%T encodes keys %v, want the schema's properties %v", value, got, want)
			}
			for _, required := range spec.Required {
				if _, ok := fields[required]; !ok {
					t.Errorf("%T omits required property %q", value, required)
				}
			}
		})
	}
}
