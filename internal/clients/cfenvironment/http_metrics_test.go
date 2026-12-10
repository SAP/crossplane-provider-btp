package environments

import (
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cloudfoundry/go-cfclient/v3/config"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func TestCFHTTPMetrics(t *testing.T) {
	resetCFCache()
	t.Cleanup(resetCFCache)
	reg := apirequesttest.InstallCalls(t)
	var redirects, discovery, logins, denied, success atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			redirects.Add(1)
			http.Redirect(w, r, "/discovery", http.StatusFound)
		case "GET /discovery":
			discovery.Add(1)
			_, _ = fmt.Fprintf(w, `{"links":{"login":{"href":%[1]q},"uaa":{"href":%[1]q}}}`, "http://"+r.Host+"/uaa")
		case "POST /uaa/oauth/token":
			http.Redirect(w, r, "/uaa/intermediate", http.StatusTemporaryRedirect)
		case "POST /uaa/intermediate":
			http.Redirect(w, r, "/uaa/grant", http.StatusTemporaryRedirect)
		case "POST /uaa/grant":
			n := logins.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"at%d","token_type":"Bearer","expires_in":3600,"refresh_token":"rt"}`, n)
		case "GET /v3/organizations/guid":
			switch r.Header.Get("Authorization") {
			case "Bearer at2":
				denied.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"errors":[{"code":10002,"title":"CF-NotAuthenticated","detail":"expired"}]}`)
			case "Bearer at3":
				success.Add(1)
				_, _ = io.WriteString(w, `{"guid":"guid","name":"org"}`)
			default:
				t.Error("unexpected CF access token")
				w.WriteHeader(http.StatusForbidden)
			}
		case "POST /v3/example":
			http.Redirect(w, r, "/oauth/token", http.StatusTemporaryRedirect)
		case "POST /oauth/token":
			if r.Header.Get("Authorization") != "Bearer at3" {
				t.Error("missing API access token after redirect")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newClient := func() (*organizationClient, error) {
		return newOrganizationClient("org", srv.URL, "guid", "u", "pw", "sap.ids")
	}
	_, err := newClient()
	require.ErrorContains(t, err, "invalid_grant")
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "cf", Type: "request", Status: "302"}: 1,
		{API: "cf", Type: "request", Status: "200"}: 1,
		{API: "cf", Type: "login", Status: "307"}:   2,
		{API: "cf", Type: "login", Status: "401"}:   1,
	})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := newClient(); err != nil {
				t.Errorf("retry/warm constructor: %v", err)
			}
		})
	}
	wg.Wait()
	client, err := newClient()
	require.NoError(t, err)
	require.EqualValues(t, 2, logins.Load(), "failed constructor retried once; warm constructors reused the token")
	require.EqualValues(t, 2, discovery.Load())
	require.EqualValues(t, 2, redirects.Load())

	cfg, err := cachedCFConfig(srv.URL, "u", "pw", "sap.ids")
	require.NoError(t, err)
	for _, httpClient := range []*http.Client{cfg.HTTPClient(), cfg.HTTPAuthClient()} {
		require.Equal(t, config.DefaultRequestTimeout, httpClient.Timeout)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		require.ErrorContains(t, httpClient.CheckRedirect(req, make([]*http.Request, 10)), "maximum allowed redirects")
	}
	for range 2 {
		org, err := client.c.Organizations.Get(t.Context(), "guid")
		require.NoError(t, err)
		require.Equal(t, "org", org.Name)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v3/example", nil)
	require.NoError(t, err)
	resp, err := cfg.HTTPAuthClient().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	require.EqualValues(t, 3, logins.Load(), "401 must cause exactly one reauthentication")
	require.EqualValues(t, 1, denied.Load())
	require.EqualValues(t, 2, success.Load(), "one replay followed by one warm request")
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "cf", Type: "request", Status: "302"}: redirects.Load(),
		{API: "cf", Type: "request", Status: "200"}: discovery.Load() + success.Load(),
		{API: "cf", Type: "request", Status: "401"}: denied.Load(),
		{API: "cf", Type: "request", Status: "307"}: 1,
		{API: "cf", Type: "request", Status: "204"}: 1,
		{API: "cf", Type: "login", Status: "307"}:   2 * logins.Load(),
		{API: "cf", Type: "login", Status: "401"}:   1,
		{API: "cf", Type: "login", Status: "200"}:   logins.Load() - 1,
	})
}

func TestCFLoginClassificationIncompleteChain(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test/uaa/oauth/token", nil)
	require.NoError(t, err)
	require.True(t, isCFLogin(req))
	require.False(t, isCFLogin(nil))
	req.Response = &http.Response{}
	require.False(t, isCFLogin(req), "missing previous request")
	req.Response.Request = &http.Request{}
	require.False(t, isCFLogin(req), "missing previous URL")
	req.Response.Request = req
	require.False(t, isCFLogin(req), "cyclic redirect chain")
}

func TestCFHTTPMetricsTLSVerification(t *testing.T) {
	reg := apirequesttest.InstallCalls(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("TLS unexpectedly accepted an untrusted certificate")
	}))
	defer srv.Close()
	_, err := cachedCFConfig(srv.URL, "u", "pw", "")
	var unknown x509.UnknownAuthorityError
	require.ErrorAs(t, err, &unknown)
	apirequesttest.AssertCalls(t, reg, nil)
}
