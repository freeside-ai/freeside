package strictjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

func RejectDuplicateJSONKeys(out []byte) error {
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := checkJSONValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("runtime JSON contains more than one top-level value")
		}
		return err
	}
	return nil
}

func checkJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("runtime JSON object key is not a string")
			}
			folded := foldJSONKey(key)
			if _, duplicate := seen[folded]; duplicate {
				return errors.New("runtime JSON object contains a duplicate key")
			}
			seen[folded] = struct{}{}
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim('}') {
			return errors.New("runtime JSON object is not terminated")
		}
	case '[':
		for dec.More() {
			if err := checkJSONValue(dec); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil {
			return err
		}
		if end != json.Delim(']') {
			return errors.New("runtime JSON array is not terminated")
		}
	default:
		return errors.New("runtime JSON contains an unexpected delimiter")
	}
	return nil
}

func foldJSONKey(key string) string {
	var out strings.Builder
	out.Grow(len(key))
	for _, r := range key {
		for {
			next := unicode.SimpleFold(r)
			if next <= r {
				r = next
				break
			}
			r = next
		}
		out.WriteRune(r)
	}
	return out.String()
}
