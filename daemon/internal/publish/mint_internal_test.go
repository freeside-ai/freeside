package publish

import "testing"

func TestPublicationPermissionsKeepTheNarrowerSetForAnInvalidStance(t *testing.T) {
	t.Parallel()
	permissions, scopes := publicationPermissions("")
	if permissions != PublishPermissions {
		t.Errorf("invalid stance permissions = %+v, want %+v", permissions, PublishPermissions)
	}
	if _, ok := scopes["workflows"]; ok {
		t.Errorf("invalid stance scopes = %v, want no workflows", scopes)
	}
}
