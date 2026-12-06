package signet

import (
	"encoding/base64"
	"testing"
)

func TestParseDeviceTokenRefusesEveryMalformedShapeAtTheParser(t *testing.T) {
	t.Parallel()
	id := base64.RawURLEncoding.EncodeToString([]byte("device-1"))
	secret := base64.RawURLEncoding.EncodeToString([]byte("secret"))
	if got, ok := parseDeviceToken(deviceTokenPrefix + "." + id + "." + secret); !ok || got != "device-1" {
		t.Fatalf("well-formed token parsed as (%q, %v), want (device-1, true)", got, ok)
	}
	malformed := map[string]string{
		"empty":             "",
		"one segment":       deviceTokenPrefix,
		"two segments":      deviceTokenPrefix + "." + id,
		"four segments":     deviceTokenPrefix + "." + id + "." + secret + "." + secret,
		"wrong prefix":      "fsd2." + id + "." + secret,
		"empty device id":   deviceTokenPrefix + ".." + secret,
		"empty secret":      deviceTokenPrefix + "." + id + ".",
		"invalid base64 id": deviceTokenPrefix + ".!!!." + secret,
		"padded base64 id":  deviceTokenPrefix + "." + base64.URLEncoding.EncodeToString([]byte("device-1")) + "." + secret,
	}
	for name, token := range malformed {
		if got, ok := parseDeviceToken(token); ok {
			t.Errorf("%s: parseDeviceToken(%q) = (%q, true), want a refusal", name, token, got)
		}
	}
}
