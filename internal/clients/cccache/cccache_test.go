package cccache

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

func resetCache() {
	mu.Lock()
	cache = map[string]*http.Client{}
	mu.Unlock()
}

// tokenServer counts token POSTs (logins) and serves everything else 200.
func tokenServer(t *testing.T, expiresIn int) (url string, logins *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			n.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "bearer", "expires_in": expiresIn})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

func cfgFor(url string) *clientcredentials.Config {
	return &clientcredentials.Config{ClientID: "cid", ClientSecret: "sec", TokenURL: url + "/oauth/token"}
}

// Same credential reused across many uses -> one login.
func TestCCCache_ReusesToken(t *testing.T) {
	resetCache()
	url, logins := tokenServer(t, 3600)
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		c := HTTPClient(ctx, cfgFor(url), apirequest.XSUAA)
		if _, err := c.Get(url + "/resource"); err != nil {
			t.Fatalf("get: %v", err)
		}
	}
	if got := logins.Load(); got != 1 {
		t.Errorf("logins across 50 uses = %d, want 1 (token reused)", got)
	}
}

// Concurrent uses of one credential -> one login.
func TestCCCache_ConcurrentOneLogin(t *testing.T) {
	resetCache()
	url, logins := tokenServer(t, 3600)
	ctx := context.Background()
	c := HTTPClient(ctx, cfgFor(url), apirequest.XSUAA)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(url + "/resource")
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	if got := logins.Load(); got != 1 {
		t.Errorf("logins across 50 concurrent uses = %d, want 1", got)
	}
}

// Same key returns the same cached client instance.
func TestCCCache_SameKeySameClient(t *testing.T) {
	resetCache()
	url, _ := tokenServer(t, 3600)
	ctx := context.Background()
	a := HTTPClient(ctx, cfgFor(url), apirequest.XSUAA)
	b := HTTPClient(ctx, cfgFor(url), apirequest.XSUAA)
	if a != b {
		t.Error("same credential must return the same cached *http.Client")
	}
}

// Distinct credentials get distinct clients and distinct logins.
func TestCCCache_DistinctCredsDistinctLogins(t *testing.T) {
	resetCache()
	u1, l1 := tokenServer(t, 3600)
	u2, l2 := tokenServer(t, 3600)
	ctx := context.Background()
	c1 := HTTPClient(ctx, cfgFor(u1), apirequest.XSUAA)
	c2 := HTTPClient(ctx, cfgFor(u2), apirequest.XSUAA)
	if c1 == c2 {
		t.Fatal("distinct credentials must not share a client")
	}
	_, _ = c1.Get(u1 + "/r")
	_, _ = c2.Get(u2 + "/r")
	if l1.Load() != 1 || l2.Load() != 1 {
		t.Errorf("distinct-credential logins = (%d,%d), want (1,1)", l1.Load(), l2.Load())
	}
}

// Configs differing only in EndpointParams or AuthStyle must not share a client.
func TestCCCache_KeyIncludesEndpointParamsAndAuthStyle(t *testing.T) {
	resetCache()
	ctx := context.Background()
	base := HTTPClient(ctx, cfgFor("http://x"), apirequest.XSUAA)

	withParams := cfgFor("http://x")
	withParams.EndpointParams = map[string][]string{"resource": {"r"}}
	if HTTPClient(ctx, withParams, apirequest.XSUAA) == base {
		t.Error("distinct EndpointParams must not share a client")
	}

	withStyle := cfgFor("http://x")
	withStyle.AuthStyle = oauth2.AuthStyleInParams
	if HTTPClient(ctx, withStyle, apirequest.XSUAA) == base {
		t.Error("distinct AuthStyle must not share a client")
	}
}

// A cancelled creation ctx must not break later token refreshes.
func TestCCCache_SurvivesCancelledCtx(t *testing.T) {
	resetCache()
	// expires_in below oauth2's 10s expiryDelta -> every request refetches the token.
	url, logins := tokenServer(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	c := HTTPClient(ctx, cfgFor(url), apirequest.XSUAA)
	cancel()
	if _, err := c.Get(url + "/resource"); err != nil {
		t.Fatalf("get after ctx cancel: %v", err)
	}
	if logins.Load() != 1 {
		t.Errorf("logins = %d, want 1", logins.Load())
	}
}

func TestCCCache_HTTPMetrics(t *testing.T) {
	for _, order := range [][2]apirequest.API{
		{apirequest.CISSaaSProvisioning, apirequest.XSUAA},
		{apirequest.XSUAA, apirequest.CISSaaSProvisioning},
	} {
		t.Run(string(order[0])+"_creates_entry", func(t *testing.T) {
			reg := apirequesttest.InstallCalls(t)
			url, logins := tokenServer(t, 3600)
			ctx := t.Context()
			shared := HTTPClient(ctx, cfgFor(url), order[0])
			require.Same(t, shared, HTTPClient(ctx, cfgFor(url), order[1]))
			require.Zero(t, logins.Load())
			apirequesttest.AssertCalls(t, reg, nil)

			const concurrent = 8
			var data [2]atomic.Int64
			var clients [2]*http.Client
			for i, api := range order {
				clients[i] = btp.WrapOAuthAPITransport(HTTPClient(ctx, cfgFor(url), api), func(base http.RoundTripper) http.RoundTripper {
					return apirequest.WrapCalls(countingTransport{base, &data[i]}, api, nil, nil)
				})
			}
			call := func(c *http.Client) {
				if resp, err := c.Get(url + "/resource"); assert.NoError(t, err) {
					assert.NoError(t, resp.Body.Close())
				}
			}
			call(clients[1]) // The first user of the token need not be the entry creator.
			var wg sync.WaitGroup
			for i := range concurrent {
				wg.Go(func() { call(clients[i%len(clients)]) })
			}
			wg.Wait()
			require.Same(t, shared, HTTPClient(ctx, cfgFor(url), order[1]))
			require.EqualValues(t, 1, logins.Load())
			require.EqualValues(t, concurrent/2, data[0].Load())
			require.EqualValues(t, concurrent/2+1, data[1].Load())
			apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
				{API: string(order[0]), Type: "login", Status: "200"}:   logins.Load(),
				{API: string(order[0]), Type: "request", Status: "200"}: data[0].Load(),
				{API: string(order[1]), Type: "request", Status: "200"}: data[1].Load(),
			})
		})
	}
}

type countingTransport struct {
	base http.RoundTripper
	hits *atomic.Int64
}

func (c countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.hits.Add(1)
	if c.base == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return c.base.RoundTrip(req)
}

func TestCCCache_HTTPMetricsRefreshFailure(t *testing.T) {
	reg := apirequesttest.InstallCalls(t)
	const tokenPath = "/custom-token"
	var logins, rejected, data atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			assert.Equal(t, http.MethodPost, r.Method)
			id, secret, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "cid", id)
			assert.Equal(t, "sec", secret)
			w.Header().Set("Content-Type", "application/json")
			if logins.Add(1) == 2 {
				rejected.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
				return
			}
			// A one-second expiry is within OAuth2's ten-second refresh buffer.
			_, _ = w.Write([]byte(`{"access_token":"fake-token","token_type":"Bearer","expires_in":1}`))
		case "/resource":
			data.Add(1)
			assert.Equal(t, "Bearer fake-token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := cfgFor(srv.URL)
	cfg.TokenURL = srv.URL + tokenPath
	cfg.AuthStyle = oauth2.AuthStyleInHeader
	shared := HTTPClient(ctx, cfg, apirequest.CISSaaSProvisioning)
	cancel()
	require.Same(t, shared, HTTPClient(t.Context(), cfg, apirequest.XSUAA))
	client := btp.WrapOAuthAPITransport(shared, func(base http.RoundTripper) http.RoundTripper {
		return apirequest.WrapCalls(base, apirequest.XSUAA, nil, nil)
	})

	for i := range 3 {
		resp, err := client.Get(srv.URL + "/resource")
		if i == 1 {
			var tokenErr *oauth2.RetrieveError
			require.ErrorAs(t, err, &tokenErr)
			require.Equal(t, http.StatusUnauthorized, tokenErr.Response.StatusCode)
			require.EqualValues(t, 1, data.Load(), "failed refresh must not send a data request")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, http.StatusNoContent, resp.StatusCode)
		require.NoError(t, resp.Body.Close())
	}
	require.EqualValues(t, 3, logins.Load())
	require.EqualValues(t, 1, rejected.Load())
	require.EqualValues(t, 2, data.Load())
	apirequesttest.AssertCalls(t, reg, map[apirequesttest.Call]int64{
		{API: "cis-saas-provisioning", Type: "login", Status: "200"}: logins.Load() - rejected.Load(),
		{API: "cis-saas-provisioning", Type: "login", Status: "401"}: rejected.Load(),
		{API: "xsuaa", Type: "request", Status: "204"}:               data.Load(),
	})
}
