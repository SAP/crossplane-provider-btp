package rolecollectionuserassignment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/google/go-cmp/cmp"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
	xsuaa "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-xsuaa-service-api-go/pkg"
	"github.com/sap/crossplane-provider-btp/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPMetrics(t *testing.T) {
	const api = "xsuaa"
	const tokenPath = "/auth/custom-grant"
	reg := apirequesttest.InstallCalls(t)
	var tokens, data atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == tokenPath:
			tokens.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"fake-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodPut && r.URL.Path == "/sap/rest/user/origin/origin/name/user/rolecollections/collection":
			data.Add(1)
			assert.Equal(t, "Bearer fake-token", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	client := NewXsuaaUserRoleAssigner(t.Context(), "test-id", "test-secret", srv.URL+tokenPath, srv.URL)
	for range 2 {
		require.NoError(t, client.AssignRole(t.Context(), "origin", "user", "collection"))
	}
	require.EqualValues(t, 1, tokens.Load())
	require.EqualValues(t, 2, data.Load())

	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: api, Type: "login", Status: "200"}:   tokens.Load(),
		{API: api, Type: "request", Status: "200"}: data.Load(),
	})
}

func TestContainsRole(t *testing.T) {
	tests := map[string]struct {
		user           *xsuaa.XSUser
		role           string
		expectContains bool
	}{
		"nil list": {
			user:           &xsuaa.XSUser{RoleCollections: nil},
			role:           "role3",
			expectContains: false,
		},
		"empty list": {
			user:           &xsuaa.XSUser{RoleCollections: []string{}},
			role:           "role3",
			expectContains: false,
		},
		"wrong roles": {
			user:           &xsuaa.XSUser{RoleCollections: []string{"role1", "role2"}},
			role:           "role3",
			expectContains: false,
		},
		"right roles": {
			user:           &xsuaa.XSUser{RoleCollections: []string{"role1", "role2", "role3"}},
			role:           "role3",
			expectContains: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			containsRole := containsRole(tc.user, tc.role)
			if containsRole != tc.expectContains {
				t.Errorf("containsRole() = %v, want %v", containsRole, tc.expectContains)
			}
		})
	}

}

func TestHasRole(t *testing.T) {
	const roleCollection = "Subaccount Administrator"

	type want struct {
		o   bool
		err error
	}

	tests := map[string]struct {
		userApiFake *userApiFake
		want        want
	}{
		"AuthError": {
			userApiFake: newUserApiFake(InvalidCreds, roleCollection),
			want: want{
				o:   false,
				err: oauthError,
			},
		},
		"ApiError": {
			userApiFake: newUserApiFake(InternalServerError, roleCollection),
			want: want{
				o:   false,
				err: internalServerError,
			},
		},
		"Not existing user": {
			userApiFake: newUserApiFake(NoUser, roleCollection),
			want: want{
				o:   false,
				err: nil,
			},
		},
		"User without role": {
			userApiFake: newUserApiFake(UserWithoutRole, roleCollection),
			want: want{
				o:   false,
				err: nil,
			},
		},
		"User has role": {
			userApiFake: newUserApiFake(UserWithRole, roleCollection),
			want: want{
				o:   true,
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaUserRoleAssigner{
				userApi: tc.userApiFake,
			}
			hasRole, err := assigner.HasRole(context.Background(), "origin", "username", roleCollection)
			if hasRole != tc.want.o {
				t.Errorf("HasRole() = %v, want %v", hasRole, tc.want.o)
			}
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.Has Role(...) error: -want, +got:\n", diff)
			}

		})
	}
}

func TestAssignRole(t *testing.T) {
	const roleCollection = "Subaccount Administrator"

	type want struct {
		err error
	}

	tests := map[string]struct {
		userApiFake *userApiFake
		want        want
	}{
		"ApiError": {
			userApiFake: newUserApiFake(InternalServerError, roleCollection),
			want: want{
				err: internalServerError,
			},
		},
		"Assign successfully": {
			userApiFake: newUserApiFake(NoUser, roleCollection),
			want: want{
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaUserRoleAssigner{
				userApi: tc.userApiFake,
			}
			err := assigner.AssignRole(context.Background(), "origin", "username", roleCollection)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.AssignRole(...) error: -want, +got:\n", diff)
			}

		})
	}
}

func TestRevokeRole(t *testing.T) {
	const roleCollection = "Subaccount Administrator"

	type want struct {
		err error
	}

	tests := map[string]struct {
		userApiFake *userApiFake
		want        want
	}{
		"ApiError": {
			userApiFake: newUserApiFake(InternalServerError, roleCollection),
			want: want{
				err: internalServerError,
			},
		},
		"Revoke successfully": {
			userApiFake: newUserApiFake(UserWithRole, roleCollection),
			want: want{
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaUserRoleAssigner{
				userApi: tc.userApiFake,
			}
			err := assigner.RevokeRole(context.Background(), "origin", "username", roleCollection)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.RevokeRole(...) error: -want, +got:\n", diff)
			}

		})
	}
}

// TestAssignRole_SurfacesErrorBody verifies that an XSUAA GenericOpenAPIError
// carrying a response body is unwrapped via SpecifyAPIError.
func TestAssignRole_SurfacesErrorBody(t *testing.T) {
	assigner := &XsusaaUserRoleAssigner{
		userApi: userApiFake{BodyErr: testutils.NewXsuaaAPIError([]byte(`{"error":"insufficient_scope"}`))},
	}
	err := assigner.AssignRole(context.Background(), "origin", "user", "rc")
	if err == nil || !strings.Contains(err.Error(), "insufficient_scope") {
		t.Fatalf("want error containing body, got %v", err)
	}
}
