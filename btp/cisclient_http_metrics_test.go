package btp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func TestCISHTTPMetrics(t *testing.T) {
	// Swaps the process recorder and the CIS base-client hook; not parallel.
	for _, tc := range []struct {
		name       string
		tokenFails bool
	}{
		{name: "shared token and per-SDK requests"},
		{name: "token rejection and OAuth auth-style retry", tokenFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := apirequesttest.InstallCalls(t)
			var login, accounts, entitlements, provisioning atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /auth/oauth/token":
					login.Add(1)
					if tc.tokenFails {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
						return
					}
					_, _ = io.WriteString(w, `{"access_token":"test-token","token_type":"Bearer","expires_in":3600}`)
				case "GET /accounts/v1/globalAccount":
					accounts.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{}`)
				case "GET /region/entitlements/v1/assignments":
					entitlements.Add(1)
					_, _ = io.WriteString(w, `{}`)
				case "GET /provisioning/v1/availableEnvironments":
					provisioning.Add(1)
					_, _ = io.WriteString(w, `{"availableEnvironments":[]}`)
				default:
					t.Errorf("unexpected exchange: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			original := newBaseHTTPClientFn
			newBaseHTTPClientFn = srv.Client
			t.Cleanup(func() { newBaseHTTPClientFn = original })
			cred := &Credentials{CISCredential: &CISCredential{GrantType: grantTypeClientCredentials}}
			cis := cred.CISCredential
			cis.Uaa.Clientid, cis.Uaa.Clientsecret, cis.Uaa.Url = "test-client", "test-secret", srv.URL+"/auth"
			cis.Endpoints.AccountsServiceUrl = srv.URL
			cis.Endpoints.EntitlementsServiceUrl = srv.URL + "/region"
			cis.Endpoints.ProvisioningServiceUrl = srv.URL
			t.Cleanup(func() { clientCache.Delete(credentialCacheKey(cred)) })

			client := NewServiceClientWithCisCredential(cred)
			apirequesttest.AssertCalls(t, reg, nil)
			// An SDK other than Accounts initiates the shared login.
			_, resp, err := client.ProvisioningServiceClient.GetAvailableEnvironments(t.Context()).Authorization("unused-sdk-header").Execute()
			if tc.tokenFails {
				var tokenErr *oauth2.RetrieveError
				require.ErrorAs(t, err, &tokenErr)
				require.Equal(t, http.StatusUnauthorized, tokenErr.Response.StatusCode)
				require.Nil(t, resp)
				require.EqualValues(t, 2, login.Load(), "OAuth probes both auth styles on a failed first exchange")
				require.Zero(t, accounts.Load()+entitlements.Load()+provisioning.Load())
				apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
					{API: "cis-accounts", Type: "login", Status: "401"}: login.Load(),
				})
				return
			}
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			loginAndProvisioning := map[apirequesttest.Call]int64{
				{API: "cis-accounts", Type: "login", Status: "200"}:       1,
				{API: "cis-provisioning", Type: "request", Status: "200"}: 1,
			}
			apirequesttest.AssertCalls(t, reg, loginAndProvisioning)
			warm := NewServiceClientWithCisCredential(cred)
			require.Same(t, client.AccountsServiceClient, warm.AccountsServiceClient)
			apirequesttest.AssertCalls(t, reg, loginAndProvisioning)

			_, resp, err = warm.AccountsServiceClient.GlobalAccountOperationsAPI.GetGlobalAccount(t.Context()).Execute()
			require.Error(t, err)
			require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
			for range 2 {
				_, resp, err = warm.EntitlementsServiceClient.GetDirectoryAssignments(t.Context()).Execute()
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, resp.StatusCode)
			}
			require.EqualValues(t, 1, login.Load())
			require.EqualValues(t, 1, accounts.Load())
			require.EqualValues(t, 2, entitlements.Load())
			require.EqualValues(t, 1, provisioning.Load())
			apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
				{API: "cis-accounts", Type: "login", Status: "200"}:       login.Load(),
				{API: "cis-accounts", Type: "request", Status: "503"}:     accounts.Load(),
				{API: "cis-entitlements", Type: "request", Status: "200"}: entitlements.Load(),
				{API: "cis-provisioning", Type: "request", Status: "200"}: provisioning.Load(),
			})
		})
	}
}
