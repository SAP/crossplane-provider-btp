package servicemanager

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/sap/crossplane-provider-btp/internal"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

type markingTransport struct {
	base http.RoundTripper
}

func (tr markingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Test-Client", "supplied")
	return tr.base.RoundTrip(req)
}

func TestServiceManagerHTTPMetrics(t *testing.T) {
	for _, tokenFails := range []bool{false, true} {
		name := "supplied client, warm token and data failure"
		if tokenFails {
			name = "default client, login failure"
		}
		t.Run(name, func(t *testing.T) {
			reg := apirequesttest.InstallCalls(t)
			var login, ok, denied atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !tokenFails && r.Header.Get("X-Test-Client") != "supplied" {
					t.Error("did not use the supplied transport")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /auth/oauth/token":
					http.Redirect(w, r, "/grant", http.StatusTemporaryRedirect)
				case "POST /grant":
					login.Add(1)
					if tokenFails {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
						return
					}
					_, _ = io.WriteString(w, `{"access_token":"at","token_type":"Bearer","expires_in":3600}`)
				case "GET /v1/service_offerings":
					if r.Header.Get("Authorization") != "Bearer at" {
						t.Error("missing access token")
					}
					if r.URL.Query().Get("fieldQuery") == "denied" {
						denied.Add(1)
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"error":"denied"}`)
						return
					}
					http.Redirect(w, r, "/oauth/token", http.StatusTemporaryRedirect)
				case "GET /oauth/token":
					if r.Header.Get("Authorization") != "Bearer at" {
						t.Error("missing access token after redirect")
					}
					ok.Add(1)
					_, _ = io.WriteString(w, `{"items":[]}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			ctx := t.Context()
			if !tokenFails {
				base := srv.Client().Transport
				srv.Client().Transport = markingTransport{base}
				ctx = context.WithValue(ctx, oauth2.HTTPClient, srv.Client())
			}
			client, err := NewServiceManagerClient(ctx, &BindingCredentials{
				Clientid: internal.Ptr("client"), Clientsecret: internal.Ptr("secret"),
				Url: internal.Ptr(srv.URL + "/auth"), SmUrl: &srv.URL,
			})
			require.NoError(t, err)
			apirequesttest.AssertCalls(t, reg, nil)

			if tokenFails {
				_, _, err := client.GetServiceOfferings(ctx).Execute()
				require.ErrorContains(t, err, "invalid_client")
				require.EqualValues(t, 2, login.Load(), "OAuth probes one alternate auth style")
				require.Zero(t, ok.Load()+denied.Load())
				apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
					{API: "service-manager", Type: "login", Status: "307"}: login.Load(),
					{API: "service-manager", Type: "login", Status: "401"}: login.Load(),
				})
				return
			}

			for range 2 {
				_, _, err := client.GetServiceOfferings(ctx).Execute()
				require.NoError(t, err)
			}
			_, resp, err := client.GetServiceOfferings(ctx).FieldQuery("denied").Execute()
			require.ErrorContains(t, err, "403")
			require.Equal(t, http.StatusForbidden, resp.StatusCode)
			require.EqualValues(t, 1, login.Load())
			require.EqualValues(t, 2, ok.Load())
			require.EqualValues(t, 1, denied.Load())
			require.IsType(t, markingTransport{}, srv.Client().Transport, "caller-owned transport was mutated")
			apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
				{API: "service-manager", Type: "login", Status: "307"}:   login.Load(),
				{API: "service-manager", Type: "login", Status: "200"}:   login.Load(),
				{API: "service-manager", Type: "request", Status: "307"}: ok.Load(),
				{API: "service-manager", Type: "request", Status: "200"}: ok.Load(),
				{API: "service-manager", Type: "request", Status: "403"}: denied.Load(),
			})
		})
	}
}
