package entitlement

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/internal"
	accountsclient "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-accounts-service-api-go/pkg"
	entclient "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-entitlements-service-api-go/pkg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescribeInstanceDirectoryAssignment(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		for _, tc := range []struct {
			name          string
			parent        string
			accountStatus int
			scopedStatus  int
			assigned      bool
			wantError     bool
		}{
			{name: "directory assignment", parent: "azure", assigned: true},
			{name: "root subaccount", parent: "global"},
			{name: "unassigned in directory", parent: "azure"},
			{name: "account lookup fails", accountStatus: http.StatusForbidden, wantError: true},
			{name: "directory lookup fails", parent: "azure", scopedStatus: http.StatusServiceUnavailable, wantError: true},
		} {
			name := tc.name
			if fresh {
				name += "/fresh"
			}
			t.Run(name, func(t *testing.T) {
				resetDescribeState()
				t.Cleanup(resetDescribeState)
				var scopes []string
				accountCalls := 0
				response := entclient.EntitledAndAssignedServicesResponseObject{
					EntitledServices: []entclient.EntitledServicesResponseObject{{
						Name:         internal.Ptr("auditlog-management"),
						ServicePlans: []entclient.ServicePlanResponseObject{{Name: internal.Ptr("default")}},
					}},
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/accounts/v1/subaccounts/eu-1":
						accountCalls++
						if tc.accountStatus != 0 {
							w.WriteHeader(tc.accountStatus)
							return
						}
						assert.NoError(t, json.NewEncoder(w).Encode(accountsclient.SubaccountResponseObject{
							Guid: "eu-1", ParentGUID: tc.parent, GlobalAccountGUID: "global",
						}))
					case "/entitlements/v1/assignments":
						assert.Equal(t, "eu-1", r.URL.Query().Get("subaccountGUID"))
						assert.Equal(t, "auditlog-management", r.URL.Query().Get("serviceName"))
						assert.Equal(t, "default", r.URL.Query().Get("planName"))
						directory := r.URL.Query().Get("directoryGUID")
						scopes = append(scopes, directory)
						payload := response
						if directory != "" {
							assert.Equal(t, "azure", directory)
							if tc.scopedStatus != 0 {
								w.WriteHeader(tc.scopedStatus)
								return
							}
							if tc.assigned {
								payload.AssignedServices = []entclient.AssignedServiceResponseObject{{
									Name: internal.Ptr("auditlog-management"),
									ServicePlans: []entclient.AssignedServicePlanResponseObject{{
										Name: internal.Ptr("default"),
										AssignmentInfo: []entclient.AssignedServicePlanSubaccountDTO{{
											EntityId: internal.Ptr("eu-1"), EntityState: internal.Ptr("OK"), Amount: internal.Ptr(float32(1)),
										}},
									}},
								}}
							}
						}
						assert.NoError(t, json.NewEncoder(w).Encode(payload))
					default:
						t.Errorf("unexpected request: %s", r.URL)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				t.Cleanup(srv.Close)
				ecfg := entclient.NewConfiguration()
				ecfg.Servers = []entclient.ServerConfiguration{{URL: srv.URL}}
				acfg := accountsclient.NewConfiguration()
				acfg.Servers = []accountsclient.ServerConfiguration{{URL: srv.URL}}
				client := NewEntitlementsClient(btp.Client{
					AccountsServiceClient:     accountsclient.NewAPIClient(acfg),
					EntitlementsServiceClient: entclient.NewAPIClient(ecfg).ManageAssignedEntitlementsAPI,
				})
				key := ExternalNameKey{SubaccountGUID: "eu-1", ServiceName: "auditlog-management", ServicePlanName: "default"}
				describe := client.DescribeInstance
				if fresh {
					describe = client.DescribeInstanceFresh
				}
				instance, err := describe(context.Background(), key)
				if tc.wantError {
					require.Error(t, err)
					require.Nil(t, describeCacheGet(key.CacheKey()), "failed lookup must not cache a missing assignment")
					return
				}
				require.NoError(t, err)
				require.Equal(t, 1, accountCalls)
				if tc.parent == "global" {
					require.Equal(t, []string{""}, scopes)
				} else {
					require.Equal(t, []string{"", "azure"}, scopes)
				}
				if tc.assigned {
					require.NotNil(t, instance.Assignment)
					require.Equal(t, "OK", *instance.Assignment.EntityState)
					require.Equal(t, float32(1), *instance.Assignment.Amount)
				} else {
					require.Nil(t, instance.Assignment)
				}
				// Both ordinary and fresh reads populate the ordinary cache with the resolved response.
				cached, err := client.DescribeInstance(context.Background(), key)
				require.NoError(t, err)
				require.Equal(t, instance, cached)
				require.Equal(t, 1, accountCalls)
			})
		}
	}
}
