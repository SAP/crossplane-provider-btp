package btpcli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRoleCollectionAssignmentsUnmarshal verifies that the role collection user
// assignments response (shared by subaccount and directory admin lookups) is parsed
// into the expected items.
func TestRoleCollectionAssignmentsUnmarshal(t *testing.T) {
	const payload = `{"items":[{"username":"admin1@example.com","email":"admin1@example.com","origin":"sap.default"},{"username":"jdoe","email":"admin2@example.com","origin":"custom-idp"}]}`

	var resp RoleCollectionAssignmentsResponse
	require.NoError(t, json.Unmarshal([]byte(payload), &resp))

	require.Equal(t, []RoleCollectionUser{
		{Username: "admin1@example.com", Email: "admin1@example.com", Origin: "sap.default"},
		{Username: "jdoe", Email: "admin2@example.com", Origin: "custom-idp"},
	}, resp.Items)
}

// TestDedupRoleCollectionEmails verifies the shared extraction logic: empty emails are
// dropped, duplicates removed, and order preserved.
func TestDedupRoleCollectionEmails(t *testing.T) {
	items := []RoleCollectionUser{
		{Email: "admin1@example.com"},
		{Email: ""}, // technical user without an email: skipped
		{Email: "admin2@example.com"},
		{Email: "admin1@example.com"}, // duplicate: skipped
	}

	got := dedupRoleCollectionEmails(items)
	require.Equal(t, []string{"admin1@example.com", "admin2@example.com"}, got)

	// Never nil, even for an empty input.
	require.NotNil(t, dedupRoleCollectionEmails(nil))
	require.Empty(t, dedupRoleCollectionEmails(nil))
}
