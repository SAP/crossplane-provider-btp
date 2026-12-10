package environments

import (
	"crypto/tls"
	"net/http"
	"strings"
	"sync"

	"github.com/cloudfoundry/go-cfclient/v3/config"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
)

// cfConfigCache caches authenticated go-cfclient configs per credential bundle.
//
// cfenvironment builds a fresh go-cfclient on every Observe (newOrganizationClient),
// and config.New performs an eager password-grant login against the CF UAA. So each
// Observe logs in again. Concurrent per-identity logins are the documented lockout
// trigger for the shared technical user, so we reuse one authenticated config per
// credential instead of logging in every reconcile. The config carries a reused
// oauth2 token source, so the token also refreshes across reconciles.
//
// The lock is held across config.New (an eager login) so a concurrent stampede for
// one credential produces a single login. No TTL: the token source refreshes
// internally on expiry. Credential rotation changes the key, leaving the old entry
// until process restart (same trade-off as btp.clientCache).
var (
	cfCacheMu     sync.Mutex
	cfConfigCache = map[string]*config.Config{}
)

func cachedCFConfig(url, username, password, origin string) (*config.Config, error) {
	key := strings.Join([]string{url, username, password, origin}, "\x00")

	cfCacheMu.Lock()
	defer cfCacheMu.Unlock()

	if c, ok := cfConfigCache[key]; ok {
		return c, nil
	}

	opts := []config.Option{
		config.UserPassword(username, password),
		config.HttpClient(newCFHTTPClient()),
	}
	if origin != "" {
		opts = append(opts, config.Origin(origin))
	}
	cfg, err := config.New(url, opts...)
	if err != nil {
		// Do not cache a failed login; the next reconcile retries (controller-runtime
		// already applies exponential backoff to failing reconciles).
		return nil, err
	}
	cfConfigCache[key] = cfg
	return cfg, nil
}

func newCFHTTPClient() *http.Client {
	// Match the pinned SDK's configureHTTPClient defaults. It sets timeout
	// and redirect policy even for a supplied client, but can only configure
	// TLS on a bare *http.Transport, not on our metrics wrapper.
	base := http.DefaultTransport.(*http.Transport).Clone()
	if base.TLSClientConfig == nil {
		base.TLSClientConfig = &tls.Config{}
	}
	base.TLSClientConfig.InsecureSkipVerify = false

	return &http.Client{Transport: apirequest.WrapCalls(base, apirequest.CF, isCFLogin, nil)}
}

func isCFLogin(req *http.Request) bool {
	// Go links a redirected request to the previous response, whose Request
	// points back to the prior hop. CF allows at most ten requests in a chain.
	// Default to request if the chain is incomplete, cyclic or too long.
	for range 10 {
		if req == nil || req.URL == nil {
			return false
		}
		if req.Response == nil {
			// The SDK appends this route to the discovered UAA URL, which may have a path prefix.
			return req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/oauth/token")
		}
		req = req.Response.Request
	}
	return false
}
