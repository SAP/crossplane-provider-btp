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
	"github.com/sap/crossplane-provider-btp/internal"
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
		case r.Method == http.MethodGet && r.URL.Path == "/sap/rest/authorization/v2/identity-providers/origin/attributes/Groups/rolecollections/collection":
			data.Add(1)
			assert.Equal(t, "Bearer fake-token", r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	client := NewXsuaaGroupRoleAssigner(t.Context(), "test-id", "test-secret", srv.URL+tokenPath, srv.URL)
	for range 2 {
		got, err := client.HasRole(t.Context(), "origin", "group", "collection")
		require.NoError(t, err)
		require.False(t, got)
	}
	require.EqualValues(t, 1, tokens.Load())
	require.EqualValues(t, 2, data.Load())

	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: api, Type: "login", Status: "200"}:   tokens.Load(),
		{API: api, Type: "request", Status: "200"}: data.Load(),
	})
}

func TestContainsGroup(t *testing.T) {
	tests := map[string]struct {
		user           []xsuaa.RoleCollectionAttribute
		role           string
		expectContains bool
	}{
		"nil list": {
			user:           nil,
			role:           "group2",
			expectContains: false,
		},
		"empty list": {
			user:           []xsuaa.RoleCollectionAttribute{},
			role:           "group2",
			expectContains: false,
		},
		"wrong roles": {
			user: []xsuaa.RoleCollectionAttribute{{
				AttributeName:      internal.Ptr(GroupAttributeName),
				AttributeValue:     internal.Ptr("group1"),
				ComparisonOperator: internal.Ptr(GroupComparisionOperator),
			}},
			role:           "group2",
			expectContains: false,
		},
		"right groups": {
			user: []xsuaa.RoleCollectionAttribute{{
				AttributeName:      internal.Ptr(GroupAttributeName),
				AttributeValue:     internal.Ptr("group1"),
				ComparisonOperator: internal.Ptr(GroupComparisionOperator),
			}, {
				AttributeName:      internal.Ptr(GroupAttributeName),
				AttributeValue:     internal.Ptr("group2"),
				ComparisonOperator: internal.Ptr(GroupComparisionOperator),
			}},
			role:           "group2",
			expectContains: true,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			containsRole := containsGroup(tc.user, tc.role)
			if containsRole != tc.expectContains {
				t.Errorf("containsRole() = %v, want %v", containsRole, tc.expectContains)
			}
		})
	}

}

func TestHasRole(t *testing.T) {
	const roleCollection = "Subaccount Administrator"

	type args struct {
		groupName    string
		groupApiFake *groupApiFake
	}
	type want struct {
		o   bool
		err error
	}

	tests := map[string]struct {
		args args
		want want
	}{
		"AuthError": {
			args: args{
				groupName:    "group2",
				groupApiFake: newGroupApiFake(InvalidCreds, roleCollection, nil),
			},
			want: want{
				o:   false,
				err: oauthError,
			},
		},
		"ApiError": {
			args: args{
				groupName:    "group2",
				groupApiFake: newGroupApiFake(InternalServerError, roleCollection, nil),
			},
			want: want{
				o:   false,
				err: internalServerError,
			},
		},
		"NoRoleCollection": {
			args: args{
				groupName:    "group2",
				groupApiFake: newGroupApiFake(NoGroup, roleCollection, nil),
			},
			want: want{
				o:   false,
				err: notFoundError,
			},
		},
		"NoGroupMapping": {
			args: args{
				groupName:    "group2",
				groupApiFake: newGroupApiFake(GroupWithRoles, roleCollection, []string{"group1"}),
			},
			want: want{
				o:   false,
				err: nil,
			},
		},
		"HasRightGroupRole": {
			args: args{
				groupName:    "group2",
				groupApiFake: newGroupApiFake(GroupWithRoles, roleCollection, []string{"group1", "group2"}),
			},
			want: want{
				o:   true,
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaGroupRoleAssigner{
				groupApi: tc.args.groupApiFake,
			}
			hasRole, err := assigner.HasRole(context.Background(), "origin", tc.args.groupName, roleCollection)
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
		groupApiFake *groupApiFake
		want         want
	}{
		"ApiError": {
			groupApiFake: newGroupApiFake(InternalServerError, roleCollection, nil),
			want: want{
				err: internalServerError,
			},
		},
		"Assign successfully": {
			groupApiFake: newGroupApiFake(NoGroup, roleCollection, nil),
			want: want{
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaGroupRoleAssigner{
				groupApi: tc.groupApiFake,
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
		groupApiFake *groupApiFake
		want         want
	}{
		"ApiError": {
			groupApiFake: newGroupApiFake(InternalServerError, roleCollection, nil),
			want: want{
				err: internalServerError,
			},
		},
		"Revoke successfully": {
			groupApiFake: newGroupApiFake(GroupWithRoles, roleCollection, nil),
			want: want{
				err: nil,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assigner := &XsusaaGroupRoleAssigner{
				groupApi: tc.groupApiFake,
			}
			err := assigner.RevokeRole(context.Background(), "origin", "username", roleCollection)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\ne.RevokeRole(...) error: -want, +got:\n", diff)
			}

		})
	}
}

// TestHasRole_SurfacesErrorBody verifies that an XSUAA GenericOpenAPIError
// carrying a response body is unwrapped via SpecifyAPIError.
func TestHasRole_SurfacesErrorBody(t *testing.T) {
	assigner := &XsusaaGroupRoleAssigner{
		groupApi: groupApiFake{BodyErr: testutils.NewXsuaaAPIError([]byte(`{"error":"insufficient_scope"}`))},
	}
	_, err := assigner.HasRole(context.Background(), "origin", "g", "rc")
	if err == nil || !strings.Contains(err.Error(), "insufficient_scope") {
		t.Fatalf("want error containing body, got %v", err)
	}
}
