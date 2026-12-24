package stage

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
)

var intentReaderChanges = []string{
	"codex_cordon_v1 harness selection and transcript completion gate",
	"a start may name no image",
	"an intent that names no runner class is the ward's, and the ward launches nothing new",
	"an Antigravity writer's harness, ACP prompt delivery, and ACP instruction delivery come together on the cordon or not at all",
}

func TestIntentFormatNamesTheDurableShape(t *testing.T) {
	t.Parallel()
	shape := wireShape(t, reflect.TypeFor[intent](), nil)
	want := contentaddr.Sum(fmt.Appendf(nil, "reader changes %q\nprompt deliveries %q\n%s",
		intentReaderChanges, AllPromptDeliveries, shape))
	if IntentFormat != want {
		t.Fatalf("IntentFormat = %q, want %q: the durable intent's shape changed; decide whether IntentFormatWrite must rise "+
			"(if it does, add golden fixtures of the prior version under testdata/intent/ and keep reading it) and update IntentFormat; shape:\n%s",
			IntentFormat, want, shape)
	}
}

func wireShape(t *testing.T, typ reflect.Type, within []reflect.Type) string {
	t.Helper()
	if encodesItself(typ) {
		return "custom " + typ.String()
	}
	if slices.Contains(within, typ) {
		return "recursive " + typ.String()
	}
	within = append(slices.Clone(within), typ)
	switch typ.Kind() {
	case reflect.Pointer:
		return "*" + wireShape(t, typ.Elem(), within)
	case reflect.Slice:
		if typ.Elem().Kind() == reflect.Uint8 && !encodesItself(typ.Elem()) {
			return "base64"
		}
		return "[]" + wireShape(t, typ.Elem(), within)
	case reflect.Array:
		return fmt.Sprintf("[%d]%s", typ.Len(), wireShape(t, typ.Elem(), within))
	case reflect.Map:
		return "map[" + wireShape(t, typ.Key(), within) + "]" + wireShape(t, typ.Elem(), within)
	case reflect.Struct:
		return structShape(t, typ, within)
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return typ.Kind().String()
	default:
		t.Fatalf("the durable intent reaches %s, whose JSON shape this walk can't describe", typ)
		return ""
	}
}

func structShape(t *testing.T, typ reflect.Type, within []reflect.Type) string {
	t.Helper()
	var fields []string
	for field := range typ.Fields() {
		tag := field.Tag.Get("json")
		name, options, _ := strings.Cut(tag, ",")
		if tag == "-" || !field.IsExported() && !field.Anonymous {
			continue
		}
		if field.Anonymous && name == "" {
			t.Fatalf("the durable intent reaches %s, which embeds %s; teach this walk how JSON flattens it", typ, field.Name)
		}
		if name == "" {
			name = field.Name
		}
		fields = append(fields, fmt.Sprintf("%q %q %s", name, options, wireShape(t, field.Type, within)))
	}
	slices.Sort(fields)
	return "{" + strings.Join(fields, "; ") + "}"
}

func encodesItself(typ reflect.Type) bool {
	pointer := reflect.PointerTo(typ)
	return slices.ContainsFunc([]reflect.Type{
		reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](),
		reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler](),
	}, pointer.Implements)
}
