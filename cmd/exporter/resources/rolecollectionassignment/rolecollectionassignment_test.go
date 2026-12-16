package rolecollectionassignment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
)

func TestRoleCollectionAssignmentSelection(t *testing.T) {
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		Reset()
		subaccount.Reset()
	})
	viper.Set("subaccount", []string{".*"})
	btpClient := btpcli.NewClient(fakeBTPCLI(t))

	for _, tt := range []struct {
		name      string
		selector  []string
		selectAll bool
		wantIDs   []string
	}{
		{
			name:      "all retains every user assignment across role collections, origins and subaccounts",
			selectAll: true,
			wantIDs: []string{
				"sa-one/custom-idp/jdoe/Role B",
				"sa-one/custom-idp/tech-user/Role B",
				"sa-one/sap.default/jane@example.com/Role A",
				"sa-one/sap.default/john@example.com/Role B",
				"sa-two/sap.default/jane@example.com/Role A",
			},
		},
		{
			name:     "regex on user name matches the username, not the e-mail",
			selector: []string{"^jdoe$"},
			wantIDs:  []string{"sa-one/custom-idp/jdoe/Role B"},
		},
		{
			name:     "regex on user name selects a single assignment",
			selector: []string{"^john@example.com$"},
			wantIDs:  []string{"sa-one/sap.default/john@example.com/Role B"},
		},
		{
			name:     "regex on user name selects all of that user's assignments",
			selector: []string{"^jane@example.com$"},
			wantIDs: []string{
				"sa-one/sap.default/jane@example.com/Role A",
				"sa-two/sap.default/jane@example.com/Role A",
			},
		},
		{
			name:     "non matching selector keeps nothing",
			selector: []string{"nobody@example.com"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			Reset()
			subaccount.Reset()
			viper.Set(KindName, tt.selector)

			cache, err := Get(t.Context(), btpClient, resources.Options{SelectAll: tt.selectAll})
			require.NoError(t, err)
			require.Equal(t, tt.wantIDs, cache.AllIDs())

			// Reusing the selection must not call the CLI again.
			cached, err := Get(t.Context(), btpcli.NewClient("nonexistent-btp"), resources.Options{})
			require.NoError(t, err)
			require.Same(t, cache, cached)
		})
	}
}

func TestRoleCollectionAssignmentBtpResource(t *testing.T) {
	t.Parallel()
	a := &roleCollectionAssignment{origin: "sap.default", userName: "jane@example.com", roleCollectionName: "Role A", subaccountGUID: "sa-one"}
	require.Equal(t, "sa-one/sap.default/jane@example.com/Role A", a.GetID())
	require.Equal(t, "jane@example.com", a.GetDisplayName())
	require.Equal(t, "sap.default/jane@example.com/Role A", a.GetExternalName())

	for _, tt := range []struct {
		name               string
		origin             string
		userName           string
		roleCollectionName string
	}{
		{name: "missing origin", userName: "jane@example.com", roleCollectionName: "Role A"},
		{name: "missing user", origin: "sap.default", roleCollectionName: "Role A"},
		{name: "missing role collection", origin: "sap.default", userName: "jane@example.com"},
		{name: "slash in origin", origin: "sap/default", userName: "jane@example.com", roleCollectionName: "Role A"},
		{name: "slash in user name", origin: "sap.default", userName: "DOMAIN/jane", roleCollectionName: "Role A"},
		{name: "slash in role collection", origin: "sap.default", userName: "jane@example.com", roleCollectionName: "Team/Admin"},
		{name: "leading whitespace", origin: "sap.default", userName: " jane@example.com", roleCollectionName: "Role A"},
		{name: "trailing whitespace", origin: "sap.default", userName: "jane@example.com", roleCollectionName: "Role A "},
		{name: "too long", origin: "sap.default", userName: strings.Repeat("j", 500), roleCollectionName: "Role A"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &roleCollectionAssignment{origin: tt.origin, userName: tt.userName, roleCollectionName: tt.roleCollectionName}
			require.Equal(t, resources.UndefinedExternalName, a.GetExternalName())
		})
	}
}

// fakeBTPCLI writes a stub btp CLI answering the commands the selection path
// relies on: the authorized subaccount list, the role-collections list per
// subaccount, and the per-role-collection user assignments. Two subaccounts share
// the identical assignment jane/sap.default/Role A, and jane is assigned to Role B
// via a second origin, so neither may collapse into another entry. Role B in
// sa-one spans two pages, so its second assignment is only exported if the
// pagination metadata is followed.
//
// In custom-idp, jane's username "jdoe" differs from her e-mail, and "tech-user"
// has a username but no e-mail: both must be exported by username. Entries
// without a username (even with an e-mail) must be dropped.
func fakeBTPCLI(t *testing.T) string {
	t.Helper()
	cliPath := filepath.Join(t.TempDir(), "btp")
	require.NoError(t, os.WriteFile(cliPath, []byte(`#!/bin/sh
case "$*" in
  *"accounts/subaccount"*)
    echo '{"value":[{"guid":"sa-one","displayName":"sub-one","region":"sa-one"},{"guid":"sa-two","displayName":"sub-two","region":"sa-two"}]}'
    ;;
  *"security/role-collections --subaccount sa-one"*)
    echo '[{"name":"Role A"},{"name":"Role B"}]'
    ;;
  *"security/role-collections --subaccount sa-two"*)
    echo '[{"name":"Role A"}]'
    ;;
  *"security/role-collection Role A --subaccount sa-one --show-user-assignments true --page 1")
    echo '{"count":3,"totalPages":1,"items":[{"username":"jane@example.com","email":"jane@example.com","origin":"sap.default"},{"username":"","email":"","origin":"sap.default"},{"username":"","email":"orphan@example.com","origin":"sap.default"}]}'
    ;;
  *"security/role-collection Role B --subaccount sa-one --show-user-assignments true --page 1")
    echo '{"count":3,"totalPages":2,"items":[{"username":"john@example.com","email":"john@example.com","origin":"sap.default"},{"username":"tech-user","origin":"custom-idp"}]}'
    ;;
  *"security/role-collection Role B --subaccount sa-one --show-user-assignments true --page 2")
    echo '{"count":3,"totalPages":2,"items":[{"username":"jdoe","email":"jane@example.com","origin":"custom-idp"}]}'
    ;;
  *"security/role-collection Role A --subaccount sa-two --show-user-assignments true --page 1")
    echo '{"count":1,"totalPages":1,"items":[{"username":"jane@example.com","email":"jane@example.com","origin":"sap.default"}]}'
    ;;
  *) echo "unexpected command: $*" >&2; exit 1 ;;
esac
`), 0o755))
	return cliPath
}
