package publish

import (
	"testing"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

func TestClassForRepositoryVisibility(t *testing.T) {
	t.Parallel()
	boolp := func(b bool) *bool { return &b }
	valid := map[string]struct {
		resp repoVisibilityResponse
		want domain.SensitivityClass
	}{
		"public":                   {repoVisibilityResponse{Visibility: "public"}, domain.SensitivityNormal},
		"public + private=false":   {repoVisibilityResponse{Visibility: "public", Private: boolp(false)}, domain.SensitivityNormal},
		"private":                  {repoVisibilityResponse{Visibility: "private"}, domain.SensitivitySensitive},
		"internal":                 {repoVisibilityResponse{Visibility: "internal"}, domain.SensitivitySensitive},
		"private + private=true":   {repoVisibilityResponse{Visibility: "private", Private: boolp(true)}, domain.SensitivitySensitive},
		"internal + private=false": {repoVisibilityResponse{Visibility: "internal", Private: boolp(false)}, domain.SensitivitySensitive},
		"private + private=false":  {repoVisibilityResponse{Visibility: "private", Private: boolp(false)}, domain.SensitivitySensitive},
		"legacy private=true":      {repoVisibilityResponse{Private: boolp(true)}, domain.SensitivitySensitive},
		"legacy private=false":     {repoVisibilityResponse{Private: boolp(false)}, domain.SensitivityNormal},
	}
	for name, tc := range valid {
		got, err := classForRepositoryVisibility(tc.resp)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %q err %v, want %q", name, got, err, tc.want)
		}
	}

	failClosed := map[string]repoVisibilityResponse{
		"empty response":          {},
		"no signal, private nil":  {Visibility: ""},
		"public but private=true": {Visibility: "public", Private: boolp(true)},
		"unrecognized visibility": {Visibility: "secret"},
	}
	for name, resp := range failClosed {
		if got, err := classForRepositoryVisibility(resp); err == nil {
			t.Fatalf("%s: expected fail-closed error, got class %q", name, got)
		}
	}
}
