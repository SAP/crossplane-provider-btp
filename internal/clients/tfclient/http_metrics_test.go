package tfclient

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
	"github.com/stretchr/testify/require"
)

func TestCLIHTTPMetricsConfigureCache(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	recorder, err := apirequest.NewCallsRecorder(reg)
	require.NoError(t, err)
	previous := apirequest.SwapCallsRecorder(recorder)
	t.Cleanup(func() { apirequest.SwapCallsRecorder(previous) })
	latency := apirequesttest.InstallCLIResponseDuration(t)

	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/proxy/login/v2.106.1" {
			t.Errorf("unexpected CLI exchange: %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable) // existing SDK retry policy
			return
		}
		w.Header().Set("X-Cpcli-Sessionid", "sess")
		_, _ = io.WriteString(w, `{"mail":"test@example.com","issuer":"https://idp.example"}`)
	}))
	t.Cleanup(server.Close)

	provider := newBTPFrameworkProvider()
	for range 3 {
		require.NoError(t, noForkConfigureOnce(t.Context(), provider, server.URL+"/proxy/", "fixture-password"))
	}
	require.EqualValues(t, 2, hits.Load(), "initial attempt and retry only; warm Configure does no HTTP")
	assertCLICallCounts(t, reg, map[cliCall]float64{{"login", "200"}: 1, {"login", "503"}: 1})
	apirequesttest.AssertCLIResponseCounts(t, latency, map[apirequesttest.CLIResponse]uint64{
		{Type: "login", StatusClass: "2xx"}: 1,
		{Type: "login", StatusClass: "5xx"}: 1,
	})
}

func TestCLIHTTPMetricsStatusAndRoute(t *testing.T) {
	for _, tc := range []struct {
		name, path, backendStatus string
		outerStatus               int
		want                      cliCall
	}{
		{"unversioned login", "/login", "", 201, cliCall{"login", "201"}},
		{"ID token login", "/login/v2.106.1/idtoken", "", 200, cliCall{"login", "200"}},
		{"browser login", "/login/v2.106.1/browser/fixture-id", "", 200, cliCall{"login", "200"}},
		{"backend failure", "/command/v2.106.1/accounts", " 403\t", 200, cliCall{"request", "403"}},
		{"redirect", "/command/v2.106.1/accounts", "", 307, cliCall{"request", "307"}},
		{"login lookalike", "/login-extra", "500!", 202, cliCall{"request", "202"}},
		{"wrong prefix", "/nested/login/v2.106.1", "600", 404, cliCall{"request", "404"}},
		{"wrong suffix", "/login/v2.106.1/arbitrary", "099", 200, cliCall{"request", "200"}},
		{"padded number", "/data", "0500", 400, cliCall{"request", "400"}},
		{"signed number", "/data", "+500", 400, cliCall{"request", "400"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			recorder, err := apirequest.NewCallsRecorder(reg)
			require.NoError(t, err)
			resp := &http.Response{StatusCode: tc.outerStatus, Header: http.Header{}}
			resp.Header.Set(headerCLIBackendStatus, tc.backendStatus)
			base := cliTestTransport(func(*http.Request) (*http.Response, error) { return resp, nil })
			transport := recorder.Wrap(base, apirequest.BTPCLI, isCLILogin, cliMetricStatus)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://cli.example.test"+tc.path+"?id=private", nil)
			require.NoError(t, err)
			got, err := transport.RoundTrip(req)
			require.NoError(t, err)
			require.Same(t, resp, got)
			require.Equal(t, tc.outerStatus, got.StatusCode)
			assertCLICallCounts(t, reg, map[cliCall]float64{tc.want: 1})
		})
	}
}

func TestCLIResponseDurationStatusAndRoute(t *testing.T) {
	for _, tc := range []struct {
		name, path, backendStatus string
		outerStatus               int
		wantType, wantClass       string
	}{
		{"unversioned login", "/login", "", 201, "login", "2xx"},
		{"ID token login", "/login/v2.106.1/idtoken", "", 200, "login", "2xx"},
		{"browser login", "/login/v2.106.1/browser/fixture-id", "", 401, "login", "4xx"},
		{"request", "/command/v2.106.1/accounts", "", 503, "request", "5xx"},
		{"backend failure", "/command/v2.106.1/accounts", " 403\t", 200, "request", "4xx"},
		{"login lookalike", "/login-extra", "", 200, "request", "2xx"},
		{"out-of-range header", "/data", "600", 200, "request", "2xx"},
		{"signed header", "/data", "+500", 302, "request", "3xx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
			require.NoError(t, err)
			resp := &http.Response{StatusCode: tc.outerStatus, Header: http.Header{}}
			resp.Header.Set(headerCLIBackendStatus, tc.backendStatus)
			base := cliTestTransport(func(*http.Request) (*http.Response, error) { return resp, nil })
			transport := recorder.Wrap(base, isCLILogin, cliMetricStatus)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://cli.example.test"+tc.path, nil)
			require.NoError(t, err)
			got, err := transport.RoundTrip(req)
			require.NoError(t, err)
			require.Same(t, resp, got)
			apirequesttest.AssertCLIResponseCounts(t, reg, map[apirequesttest.CLIResponse]uint64{{Type: tc.wantType, StatusClass: tc.wantClass}: 1})
		})
	}
}

func TestCLIResponseDurationSkipsMissingResponse(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
	require.NoError(t, err)
	errDial := errors.New("dial failed")
	transport := recorder.Wrap(cliTestTransport(func(*http.Request) (*http.Response, error) { return nil, errDial }), isCLILogin, cliMetricStatus)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://cli.example.test/login", nil)
	require.NoError(t, err)
	resp, err := transport.RoundTrip(req)
	require.Nil(t, resp)
	require.ErrorIs(t, err, errDial)
	apirequesttest.AssertCLIResponseCounts(t, reg, nil)
}

// Debug logging drains response bodies; a slow body must not inflate the sample.
func TestCLIResponseDurationExcludesDebugBodyLogging(t *testing.T) {
	btp.SetLogger(logging.NewNopLogger())
	btp.SetDebug(true)
	t.Cleanup(func() { btp.SetDebug(false) })
	latency := apirequesttest.InstallCLIResponseDuration(t)

	const bodyDelay = 500 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Cpcli-Sessionid", "sess")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(bodyDelay)
		_, _ = io.WriteString(w, `{"mail":"test@example.com","issuer":"https://idp.example"}`)
	}))
	t.Cleanup(server.Close)

	require.NoError(t, noForkConfigureOnce(t.Context(), newBTPFrameworkProvider(), server.URL+"/", "fixture-password"))
	got := apirequesttest.GatherCLIResponseDurations(t, latency)
	require.Len(t, got, 1)
	h := got[apirequesttest.CLIResponse{Type: "login", StatusClass: "2xx"}]
	require.NotNil(t, h)
	require.EqualValues(t, 1, h.GetSampleCount())
	require.Less(t, h.GetSampleSum(), bodyDelay.Seconds())
}

type cliTestTransport func(*http.Request) (*http.Response, error)

func (f cliTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type cliCall struct{ callType, status string }

func assertCLICallCounts(t *testing.T, reg *prometheus.Registry, want map[cliCall]float64) {
	t.Helper()
	families, err := reg.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1)
	require.Equal(t, "btp_api_calls_total", families[0].GetName())
	require.Equal(t, dto.MetricType_COUNTER, families[0].GetType())
	got := map[cliCall]float64{}
	for _, metric := range families[0].Metric {
		labels := map[string]string{}
		for _, pair := range metric.Label {
			labels[pair.GetName()] = pair.GetValue()
		}
		require.Len(t, labels, 3)
		require.Equal(t, "btp-cli", labels["api"])
		got[cliCall{labels["type"], labels["status"]}] = metric.GetCounter().GetValue()
	}
	require.Equal(t, want, got)
}
