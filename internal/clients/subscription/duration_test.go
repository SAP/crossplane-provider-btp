package subscription

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/sap/crossplane-provider-btp/internal/clients/cccache"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/entitlements"
	saas "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-saas-provisioning-api-go/pkg"
)

const (
	applicationPath = "/saas-manager/v1/applications"
	latencyMetric   = "provider_btp_api_request_duration_seconds"
	attemptMetric   = "provider_btp_api_request_attempts_total"
	headerDelay     = 125 * time.Millisecond
)

func TestSubscriptionDurationRoutes(t *testing.T) {
	const app = applicationPath + "/app"
	const sub = app + "/subscription"
	for _, tc := range []struct{ name, method, prefix, path, operation string }{
		{"get", http.MethodGet, "", app + "?planName=my-plan", "get_entitled_application"},
		{"create", http.MethodPost, "", sub, "create_subscription"},
		{"delete", http.MethodDelete, "", sub, "delete_subscription"},
		{"prefix", http.MethodGet, "/api", "/api" + app, "get_entitled_application"},
		{"escaped prefix and app", http.MethodPost, "/a%2Fb", "/a%2Fb" + app + "%2Fpart/subscription", "create_subscription"},
		{"prefix with trailing slash", http.MethodDelete, "/api/", "/api/" + sub, "delete_subscription"},
		{"root slash", http.MethodGet, "/", "/" + app, "get_entitled_application"},
		{"list", http.MethodGet, "", applicationPath, ""},
		{"empty app", http.MethodGet, "", applicationPath + "/", ""},
		{"empty app on create", http.MethodPost, "", applicationPath + "//subscription", ""},
		{"nested app", http.MethodGet, "", app + "/extra", ""},
		{"trailing get slash", http.MethodGet, "", app + "/", ""},
		{"trailing create slash", http.MethodPost, "", sub + "/", ""},
		{"labels", http.MethodDelete, "", sub + "/labels", ""},
		{"update", http.MethodPatch, "", sub, ""},
		{"parameters", http.MethodPatch, "", sub + "/parameters", ""},
		{"OAuth", http.MethodPost, "", "/oauth/token", ""},
		{"get subscription route", http.MethodGet, "", sub, ""},
		{"post application route", http.MethodPost, "", app, ""},
		{"delete application route", http.MethodDelete, "", app, ""},
		{"head", http.MethodHead, "", app, ""},
		{"missing prefix", http.MethodGet, "/api", app, ""},
		{"prefix collision", http.MethodGet, "/api", "/api-extra" + app, ""},
		{"wrong prefix", http.MethodGet, "", "/api" + app, ""},
		{"prefix slash not normalized", http.MethodGet, "/api/", "/api" + app, ""},
		{"escaped static delimiter", http.MethodGet, "", applicationPath + "%2Fapp", ""},
		{"escaped subscription delimiter", http.MethodPost, "", app + "%2Fsubscription", ""},
		{"escaped suffix", http.MethodDelete, "", app + "/%73ubscription", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://saas.example"+tc.path, nil)
			before := *req.URL
			require.Equal(t, tc.operation, subscriptionDurationOperation(tc.prefix)(req))
			require.Equal(t, before, *req.URL)
			require.Equal(t, tc.method, req.Method)
		})
	}
}

type durationTestTransport func(*http.Request) (*http.Response, error)

func (f durationTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type unreadDurationBody struct{ t *testing.T }

func (b *unreadDurationBody) Read([]byte) (int, error) {
	b.t.Fatal("unexpected body read")
	return 0, io.EOF
}
func (b *unreadDurationBody) Close() error { b.t.Fatal("unexpected body close"); return nil }

func TestSubscriptionDurationTransport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recorder := apirequest.NewDurationRecorder()
		reg := prometheus.NewRegistry()
		require.NoError(t, recorder.Register(reg))
		mux := durationMetricsMux(reg)
		want := map[string]float64{}
		body := &unreadDurationBody{t}
		sentinel := errors.New("synthetic transport error")
		var req *http.Request
		var resp *http.Response
		var baseErr error
		calls := 0
		base := durationTestTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			require.Same(t, req, r)
			time.Sleep(headerDelay)
			return resp, baseErr
		})
		transport := recorder.Wrap(base, saasProvisioningService, subscriptionDurationOperation(""))
		for _, tc := range []struct {
			method string
			status int
			err    error
		}{
			{http.MethodPost, http.StatusOK, nil},
			{http.MethodPost, http.StatusAccepted, nil},
			{http.MethodPost, http.StatusTooManyRequests, nil},
			{http.MethodPost, http.StatusInternalServerError, nil},
			{http.MethodPost, http.StatusBadGateway, sentinel},
			{http.MethodPost, 0, context.Canceled},
			{http.MethodPost, 0, context.DeadlineExceeded},
			{http.MethodPost, 0, sentinel},
			{http.MethodPatch, http.StatusAccepted, nil},
		} {
			req = httptest.NewRequest(tc.method, applicationPath+"/app/subscription", nil)
			resp, baseErr = nil, tc.err
			if tc.status != 0 {
				resp = &http.Response{StatusCode: tc.status, Header: http.Header{"X-Test": {"original"}}, Body: body}
			}
			calls = 0
			got, err := transport.RoundTrip(req)
			require.True(t, err == tc.err, "expected original error %v, got %v", tc.err, err)
			require.Equal(t, 1, calls)
			if resp == nil {
				require.Nil(t, got)
			} else {
				require.Same(t, resp, got)
				require.Same(t, body, got.Body)
				require.Equal(t, "original", got.Header.Get("X-Test"))
				require.Equal(t, tc.status, got.StatusCode)
			}
			if resp != nil && tc.method == http.MethodPost {
				addLatencySample(want, "saas_provisioning", "create_subscription", headerDelay)
			}
			require.Equal(t, want, scrapeDurationSamples(t, mux))
		}
	})
}

func durationMetricsMux(reg *prometheus.Registry) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
	return mux
}

func scrapeDurationSamples(t *testing.T, mux *http.ServeMux) map[string]float64 {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code)
	samples := make(map[string]float64)
	body := w.Body.String()
	if strings.Contains(body, latencyMetric) {
		require.Equal(t, 1, strings.Count(body, "# TYPE "+latencyMetric+" histogram\n"))
	}
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, latencyMetric) || strings.HasPrefix(line, attemptMetric) {
			name, value, found := strings.Cut(line, " ")
			require.True(t, found, "missing value for %q", line)
			require.NotContains(t, samples, name)
			n, err := strconv.ParseFloat(value, 64)
			require.NoError(t, err)
			samples[name] = n
		}
	}
	return samples
}

// Include zero-valued buckets so equality also verifies the descriptor, bucket
// boundaries and exact label sets (including the absence of a SaaS counter).
func addLatencySample(samples map[string]float64, service, op string, elapsed time.Duration) {
	labels := fmt.Sprintf(`operation=%q,service=%q`, op, service)
	samples[latencyMetric+"_count{"+labels+"}"]++
	samples[latencyMetric+"_sum{"+labels+"}"] += elapsed.Seconds()
	for _, bound := range []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10} {
		key := fmt.Sprintf(`%s_bucket{%s,le="%g"}`, latencyMetric, labels, bound)
		increment := 0.0
		if elapsed.Seconds() <= bound {
			increment = 1
		}
		samples[key] += increment
	}
	samples[fmt.Sprintf(`%s_bucket{%s,le="+Inf"}`, latencyMetric, labels)]++
}

var subscriptionDurationTokenID atomic.Uint64

type delayedDurationBody struct {
	io.ReadCloser
	delay time.Duration
}

func (b *delayedDurationBody) Read(p []byte) (int, error) {
	time.Sleep(b.delay)
	b.delay = 0
	return b.ReadCloser.Read(p)
}

func TestSubscriptionDurationEndpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const prefix = "/gateway%2Ftenant/"
		const serviceURL = "https://saas.example" + prefix
		const app = "app name"
		const plan = "plan-a"
		const externalName = app + "/" + plan
		const appPath = prefix + applicationPath + "/app%20name"
		const subPath = appPath + "/subscription"
		const tokenDelay = time.Second
		const bodyDelay = 2 * time.Second
		tokenURL := fmt.Sprintf("https://token-%d.example%s", subscriptionDurationTokenID.Add(1), subPath)
		badTokenURL := fmt.Sprintf("https://token-%d.example%s", subscriptionDurationTokenID.Add(1), subPath)

		reg := prometheus.NewRegistry()
		require.NoError(t, apirequest.RegisterDuration(reg))
		require.NoError(t, entitlements.Register(reg))
		mux := durationMetricsMux(reg)
		want := scrapeDurationSamples(t, mux)

		respond := func(req *http.Request, code int, data string) *http.Response {
			return &http.Response{
				Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), StatusCode: code,
				Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(data)), Request: req,
			}
		}
		entitlementsAPI := entitlements.Wrap(entitlements.WrapDuration(durationTestTransport(func(req *http.Request) (*http.Response, error) {
			time.Sleep(headerDelay)
			return respond(req, http.StatusOK, `{}`), nil
		}), ""), "")
		for _, call := range []struct{ method, path, operation string }{
			{http.MethodGet, "/entitlements/v1/assignments", "get_directory_assignments"},
			{http.MethodPut, "/entitlements/v1/subaccountServicePlans", "set_service_plans"},
		} {
			resp, err := entitlementsAPI.RoundTrip(httptest.NewRequest(call.method, call.path, nil))
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			addLatencySample(want, "entitlements", call.operation, headerDelay)
			want[fmt.Sprintf(`%s{operation=%q,result="2xx",service="entitlements"}`, attemptMetric, call.operation)]++
		}
		require.Equal(t, want, scrapeDurationSamples(t, mux))

		createDelay := headerDelay
		tokenCalls, failedTokenCalls, apiCalls := 0, 0, 0
		base := durationTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.Body != nil {
				defer func() { require.NoError(t, req.Body.Close()) }()
			}
			switch req.URL.String() {
			case tokenURL:
				require.Equal(t, http.MethodPost, req.Method)
				tokenCalls++
				time.Sleep(tokenDelay)
				return respond(req, http.StatusOK, `{"access_token":"synthetic-token","token_type":"Bearer","expires_in":86400}`), nil
			case badTokenURL:
				failedTokenCalls++
				return respond(req, http.StatusUnauthorized, `{"error":"invalid_client"}`), nil
			}
			apiCalls++
			require.Equal(t, "saas.example", req.URL.Host)
			require.Equal(t, "Bearer synthetic-token", req.Header.Get("Authorization"))
			switch req.Method {
			case http.MethodGet:
				require.Equal(t, appPath, req.URL.EscapedPath())
				require.Equal(t, plan, req.URL.Query().Get("planName"))
				time.Sleep(headerDelay)
				resp := respond(req, http.StatusOK, `{"appName":"app name","state":"SUBSCRIBED"}`)
				resp.Body = &delayedDurationBody{ReadCloser: resp.Body, delay: bodyDelay}
				return resp, nil
			case http.MethodPost:
				require.Equal(t, subPath, req.URL.EscapedPath())
				time.Sleep(createDelay)
				return respond(req, http.StatusAccepted, `{}`), nil
			case http.MethodDelete:
				require.Equal(t, subPath, req.URL.EscapedPath())
				time.Sleep(headerDelay)
				return respond(req, http.StatusTooManyRequests, `{}`), nil
			case http.MethodPatch:
				require.Equal(t, subPath, req.URL.EscapedPath())
				time.Sleep(headerDelay)
				return respond(req, http.StatusAccepted, `{}`), nil
			default:
				return nil, fmt.Errorf("unexpected method %s", req.Method)
			}
		})
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		redirect := errors.New("synthetic redirect policy")
		original := &http.Client{Transport: &base, Timeout: 30 * time.Second, Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return redirect }}
		ctx := context.WithValue(t.Context(), oauth2.HTTPClient, original)
		shared := cccache.HTTPClient(ctx, &clientcredentials.Config{ClientID: "test-id", ClientSecret: "test-secret", TokenURL: tokenURL}, apirequest.CISSaaSProvisioning)
		first := NewSubscriptionApiHandler(ctx, "test-id", "test-secret", tokenURL, serviceURL)
		second := NewSubscriptionApiHandler(ctx, "test-id", "test-secret", tokenURL, serviceURL)

		for i, handler := range []*SubscriptionApiHandler{first, second} {
			var extra time.Duration
			if i == 0 {
				extra = tokenDelay
			} else {
				createDelay = 500 * time.Millisecond
			}
			start := time.Now()
			got, err := handler.GetSubscription(ctx, externalName)
			require.NoError(t, err)
			require.Equal(t, app, got.GetAppName())
			require.Equal(t, extra+headerDelay+bodyDelay, time.Since(start))
			id, err := handler.CreateSubscription(ctx, SubscriptionPost{appName: app, CreateSubscriptionRequestPayload: saas.CreateSubscriptionRequestPayload{PlanName: saas.PtrString(plan)}})
			require.NoError(t, err)
			require.Equal(t, externalName, id)
			require.NoError(t, handler.DeleteSubscription(ctx, externalName), "429 must still be tolerated")
			addLatencySample(want, "saas_provisioning", "get_entitled_application", headerDelay)
			addLatencySample(want, "saas_provisioning", "create_subscription", createDelay)
			addLatencySample(want, "saas_provisioning", "delete_subscription", headerDelay)
			require.Equal(t, want, scrapeDurationSamples(t, mux), "workload %d", i+1)
		}

		sharedOAuth, ok := shared.Transport.(*oauth2.Transport)
		require.True(t, ok)
		require.Same(t, &base, sharedOAuth.Base)
		for _, handler := range []*SubscriptionApiHandler{first, second} {
			private := handler.client.GetConfig().HTTPClient
			require.NotSame(t, shared, private)
			require.Equal(t, original.Timeout, private.Timeout)
			require.Same(t, jar, private.Jar)
			require.ErrorIs(t, private.CheckRedirect(nil, nil), redirect)
			privateOAuth, ok := private.Transport.(*oauth2.Transport)
			require.True(t, ok)
			require.NotSame(t, sharedOAuth, privateOAuth)
			require.Same(t, sharedOAuth.Source, privateOAuth.Source)
		}
		require.NoError(t, second.UpdateSubscription(ctx, externalName, SubscriptionPut{}))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://saas.example"+subPath, nil)
		require.NoError(t, err)
		resp, err := shared.Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, 1, tokenCalls)
		require.Equal(t, 8, apiCalls)

		failed := NewSubscriptionApiHandler(ctx, "test-id", "test-secret", badTokenURL, serviceURL)
		_, err = failed.GetSubscription(ctx, externalName)
		require.ErrorContains(t, err, "invalid_client")
		require.Positive(t, failedTokenCalls)
		require.Equal(t, 8, apiCalls, "token failure must not dispatch the API call")
		require.Equal(t, want, scrapeDurationSamples(t, mux), "update, shared client, and failed auth must not add samples")
	})
}
