package apirequest_test

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func TestWithOAuthCallsPreservesClientSettings(t *testing.T) {
	reg := apirequesttest.InstallCalls(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	base := &http.Client{
		Timeout: time.Second,
		Jar:     jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), oauth2.HTTPClient, base))
	defer cancel()
	wrappedCtx := apirequest.WithOAuthCalls(ctx, apirequest.ServiceManager, srv.URL+"/configured/token?unused=true")
	wrapped := wrappedCtx.Value(oauth2.HTTPClient).(*http.Client)
	require.NotSame(t, base, wrapped)
	require.Nil(t, base.Transport)
	require.Equal(t, base.Timeout, wrapped.Timeout)
	require.Same(t, base.Jar, wrapped.Jar)
	require.ErrorIs(t, wrapped.CheckRedirect(nil, nil), http.ErrUseLastResponse)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/configured/token"},
		{http.MethodPost, "/oauth/token"},
		{http.MethodPost, "/other/oauth/token"},
		{http.MethodGet, "/oauth/token"},
		{http.MethodPost, "/configured/token-extra"},
	} {
		req, err := http.NewRequestWithContext(wrappedCtx, tc.method, srv.URL+tc.path, nil)
		require.NoError(t, err)
		resp, err := wrapped.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	cancel()
	require.ErrorIs(t, wrappedCtx.Err(), context.Canceled)
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "service-manager", Type: "login", Status: "204"}:   2,
		{API: "service-manager", Type: "request", Status: "204"}: 3,
	})
}
