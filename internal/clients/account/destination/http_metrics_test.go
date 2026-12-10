package destination

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func TestDestinationHTTPMetrics(t *testing.T) {
	const prefix = "/destination-configuration/v1/"
	reg := apirequesttest.InstallCalls(t)
	var login, failedLogin, destinations, certificates, notFound atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /custom/auth":
			http.Redirect(w, r, "/grant", http.StatusTemporaryRedirect)
			return
		case "POST /grant":
			login.Add(1)
			_, _ = io.WriteString(w, `{"access_token":"at","token_type":"Bearer","expires_in":3600}`)
			return
		case "POST /oauth/token":
			if r.Header.Get("Authorization") == "Bearer at" {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `[]`)
				return
			}
			http.Redirect(w, r, "/rejected-grant", http.StatusTemporaryRedirect)
			return
		case "POST /rejected-grant":
			failedLogin.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_client"}`)
			return
		}

		if r.Header.Get("Authorization") != "Bearer at" {
			t.Error("missing access token")
		}
		switch r.Method + " " + r.URL.Path {
		case "POST " + prefix + "subaccountDestinations":
			http.Redirect(w, r, "/oauth/token", http.StatusTemporaryRedirect)
		case "GET " + prefix + "subaccountDestinations/demo":
			destinations.Add(1)
			w.Header().Set("ETag", "etag-demo")
			_, _ = io.WriteString(w, `{"Name":"demo","Type":"HTTP"}`)
		case "DELETE " + prefix + "subaccountCertificates/demo":
			certificates.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "GET " + prefix + "subaccountDestinations/missing", "GET " + prefix + "subaccountCertificates/missing":
			notFound.Add(1)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"missing"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cred := DestinationCredential{ClientID: "client", ClientSecret: "secret", TokenURL: srv.URL + "/custom/auth", URI: srv.URL}
	dest, err := NewDestinationClient(cred)
	require.NoError(t, err)
	cert, err := NewCertificateClient(cred)
	require.NoError(t, err)
	apirequesttest.AssertCalls(t, reg, nil)

	for range 2 {
		props, etag, err := dest.Get(t.Context(), "demo")
		require.NoError(t, err)
		require.Equal(t, "demo", props["Name"])
		require.Equal(t, "etag-demo", etag)
		require.NoError(t, cert.Delete(t.Context(), "demo"))
	}
	require.NoError(t, dest.Create(t.Context(), map[string]any{"Name": "demo", "Type": "HTTP"}))
	_, _, err = dest.Get(t.Context(), "missing")
	require.True(t, IsNotFound(err), "got %v", err)
	_, err = cert.Get(t.Context(), "missing")
	require.True(t, IsNotFound(err), "got %v", err)

	cred.TokenURL = srv.URL + "/oauth/token"
	failed, err := NewCertificateClient(cred)
	require.NoError(t, err)
	require.ErrorContains(t, failed.Delete(t.Context(), "demo"), "invalid_client")
	require.EqualValues(t, 2, login.Load(), "the two constructors must keep separate token sources")
	require.EqualValues(t, 2, failedLogin.Load(), "OAuth probes one alternate auth style")
	require.EqualValues(t, 2, destinations.Load())
	require.EqualValues(t, 2, certificates.Load(), "no data request after failed token exchange")
	require.EqualValues(t, 2, notFound.Load())
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "destination", Type: "login", Status: "200"}:   login.Load(),
		{API: "destination", Type: "login", Status: "401"}:   failedLogin.Load(),
		{API: "destination", Type: "login", Status: "307"}:   login.Load() + failedLogin.Load(),
		{API: "destination", Type: "request", Status: "307"}: 1,
		{API: "destination", Type: "request", Status: "201"}: 1,
		{API: "destination", Type: "request", Status: "200"}: destinations.Load(),
		{API: "destination", Type: "request", Status: "204"}: certificates.Load(),
		{API: "destination", Type: "request", Status: "404"}: notFound.Load(),
	})
}
