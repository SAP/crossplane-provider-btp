package apirequest_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func TestNewClientCredentialsClientPreservesClientSettings(t *testing.T) {
	reg := apirequesttest.InstallCalls(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /grant":
			http.SetCookie(w, &http.Cookie{Name: "test", Value: "token-cookie", Path: "/"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"at","token_type":"Bearer","expires_in":3600}`)
		case "POST /oauth/token": // An API request, despite the token-shaped route.
			if r.URL.Query().Has("warm") {
				if cookie, err := r.Cookie("test"); err != nil || cookie.Value != "token-cookie" {
					t.Error("warm API request did not share the token client's cookie jar")
				}
			}
			if r.Header.Get("Authorization") != "Bearer at" {
				t.Error("missing access token")
			}
			w.WriteHeader(http.StatusNoContent)
		case "POST /rejected-grant", "POST /redirect-api":
			http.Redirect(w, r, "/blocked", http.StatusTemporaryRedirect)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	base := srv.Client()
	base.Jar = jar
	base.Timeout = time.Second
	base.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	baseTransport := base.Transport
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, base)
	newClient := func(ctx context.Context, path string) *http.Client {
		return apirequest.NewClientCredentialsClient(ctx, &clientcredentials.Config{
			ClientID: "client", ClientSecret: "secret", TokenURL: srv.URL + path,
			AuthStyle: oauth2.AuthStyleInHeader,
		}, apirequest.ServiceManager)
	}
	post := func(client *http.Client, path string) (*http.Response, error) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, nil)
		require.NoError(t, err)
		return client.Do(req)
	}

	client := newClient(ctx, "/grant")
	require.NotSame(t, base, client)
	require.Equal(t, time.Second, client.Timeout)
	require.Same(t, jar, client.Jar)
	// net/http reads the jar before the transport fetches the first token.
	for _, path := range []string{"/oauth/token", "/oauth/token?warm=1"} {
		resp, err := post(client, path)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
	}
	resp, err := post(client, "/redirect-api")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)

	_, err = post(newClient(ctx, "/rejected-grant"), "/oauth/token")
	require.ErrorContains(t, err, "307 Temporary Redirect")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = post(newClient(cancelled, "/grant"), "/oauth/token")
	require.ErrorIs(t, err, context.Canceled)

	require.Same(t, baseTransport, base.Transport)
	require.Same(t, jar, base.Jar)
	require.Equal(t, time.Second, base.Timeout)
	require.ErrorIs(t, base.CheckRedirect(nil, nil), http.ErrUseLastResponse)
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "service-manager", Type: "login", Status: "200"}:   1,
		{API: "service-manager", Type: "login", Status: "307"}:   1,
		{API: "service-manager", Type: "request", Status: "204"}: 2,
		{API: "service-manager", Type: "request", Status: "307"}: 1,
	})
}
