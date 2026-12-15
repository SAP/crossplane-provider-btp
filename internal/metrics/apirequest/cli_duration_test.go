package apirequest_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest/apirequesttest"
)

type stubTransport func(*http.Request) (*http.Response, error)

func (f stubTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func newCLIRequest(t *testing.T) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://cli.example.test/command", nil)
	require.NoError(t, err)
	return req
}

func TestCLIResponseDurationStatusClass(t *testing.T) {
	errTransport := errors.New("test transport error")
	for _, tc := range []struct {
		name   string
		status int
		err    error
		class  string
	}{
		{name: "informational", status: 101, class: "1xx"},
		{name: "success", status: 204, class: "2xx"},
		{name: "redirect", status: 307, class: "3xx"},
		{name: "client error", status: 429, class: "4xx"},
		{name: "response with error", status: 502, err: errTransport, class: "5xx"},
		{name: "invalid status", status: 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
			require.NoError(t, err)
			resp := &http.Response{StatusCode: tc.status}
			transport := recorder.Wrap(stubTransport(func(*http.Request) (*http.Response, error) { return resp, tc.err }), nil, nil)
			got, gotErr := transport.RoundTrip(newCLIRequest(t))
			require.Same(t, resp, got)
			require.Equal(t, tc.err, gotErr)
			var want map[apirequesttest.CLIResponse]uint64
			if tc.class != "" {
				want = map[apirequesttest.CLIResponse]uint64{{Type: "request", StatusClass: tc.class}: 1}
			}
			apirequesttest.AssertCLIResponseCounts(t, reg, want)
		})
	}
}

func TestCLIResponseDurationMeasuresTransportCall(t *testing.T) {
	const delay = 50 * time.Millisecond
	reg := prometheus.NewPedanticRegistry()
	recorder, err := apirequest.NewCLIResponseDurationRecorder(reg)
	require.NoError(t, err)
	transport := recorder.Wrap(stubTransport(func(*http.Request) (*http.Response, error) {
		time.Sleep(delay)
		return &http.Response{StatusCode: http.StatusOK}, nil
	}), func(*http.Request) bool { return true }, nil)
	_, err = transport.RoundTrip(newCLIRequest(t))
	require.NoError(t, err)

	got := apirequesttest.GatherCLIResponseDurations(t, reg)
	require.Len(t, got, 1)
	h := got[apirequesttest.CLIResponse{Type: "login", StatusClass: "2xx"}]
	require.NotNil(t, h)
	require.EqualValues(t, 1, h.GetSampleCount())
	require.GreaterOrEqual(t, h.GetSampleSum(), delay.Seconds())
}

func TestCLIResponseDurationProcessRecorder(t *testing.T) {
	previous := apirequest.SwapCLIResponseDurationRecorder(nil)
	t.Cleanup(func() { apirequest.SwapCLIResponseDurationRecorder(previous) })
	resp := &http.Response{StatusCode: http.StatusOK}
	transport := apirequest.WrapCLIResponseDuration(stubTransport(func(*http.Request) (*http.Response, error) { return resp, nil }), nil, nil)

	got, err := transport.RoundTrip(newCLIRequest(t)) // No recorder: still delegates.
	require.NoError(t, err)
	require.Same(t, resp, got)

	// A recorder installed after the client was built still observes its calls.
	reg := apirequesttest.InstallCLIResponseDuration(t)
	_, err = transport.RoundTrip(newCLIRequest(t))
	require.NoError(t, err)
	apirequesttest.AssertCLIResponseCounts(t, reg, map[apirequesttest.CLIResponse]uint64{{Type: "request", StatusClass: "2xx"}: 1})
}
