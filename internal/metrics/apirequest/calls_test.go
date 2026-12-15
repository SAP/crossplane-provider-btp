package apirequest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestCallsPreserveExchange(t *testing.T) {
	errTransport := errors.New("test transport error")
	for _, tc := range []struct {
		name   string
		status int
		err    error
		count  bool
	}{
		{name: "no response", err: context.DeadlineExceeded},
		{name: "response with error", status: 502, err: errTransport, count: true},
		{name: "response", status: 204, count: true},
		{name: "invalid response status", status: 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			recorder, err := NewCallsRecorder(reg)
			require.NoError(t, err)
			var resp *http.Response
			body := io.NopCloser(strings.NewReader("fixture body"))
			if tc.status != 0 {
				resp = &http.Response{StatusCode: tc.status, Body: body}
			}
			base := &stubCallsTransport{response: resp, err: tc.err}
			transport := recorder.Wrap(base, BTPCLI, nil, nil)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/data", nil)
			require.NoError(t, err)
			got, gotErr := transport.RoundTrip(req)
			require.Equal(t, tc.err, gotErr)
			require.Same(t, req, base.request, "request and its context must reach the base unchanged")
			if resp == nil {
				require.Nil(t, got)
			} else {
				require.Same(t, resp, got)
				require.Equal(t, body, got.Body)
				b, err := io.ReadAll(got.Body)
				require.NoError(t, err)
				require.Equal(t, "fixture body", string(b))
			}
			families, err := reg.Gather()
			require.NoError(t, err)
			if tc.count {
				require.Len(t, families, 1)
				require.Len(t, families[0].Metric, 1)
				require.Equal(t, 1.0, families[0].Metric[0].GetCounter().GetValue())
			} else {
				require.Empty(t, families)
			}
		})
	}
}

func TestCallsTransportKeepsDefaultAndOptionalOperations(t *testing.T) {
	reg := prometheus.NewRegistry()
	recorder, err := NewCallsRecorder(reg)
	require.NoError(t, err)
	wrapped := recorder.Wrap(nil, BTPCLI, nil, nil)
	require.Same(t, http.DefaultTransport, wrapped.(*callsTransport).base)

	base := &stubCallsTransport{response: &http.Response{StatusCode: 200}}
	client := &http.Client{Transport: recorder.Wrap(base, BTPCLI, nil, nil)}
	client.CloseIdleConnections()
	require.True(t, base.idleClosed)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/data", nil)
	require.NoError(t, err)
	client.Transport.(*callsTransport).CancelRequest(req)
	require.Same(t, req, base.canceled)

	invalidAPI := recorder.Wrap(base, "https://example.test", nil, nil)
	require.Same(t, base, invalidAPI)
	_, err = invalidAPI.RoundTrip(req)
	require.NoError(t, err)
	families, err := reg.Gather()
	require.NoError(t, err)
	require.Empty(t, families)
}

func TestCLIResponseDurationTransportForwardsConnectionControl(t *testing.T) {
	recorder, err := NewCLIResponseDurationRecorder(prometheus.NewPedanticRegistry())
	require.NoError(t, err)
	base := &stubCallsTransport{}
	client := &http.Client{Transport: recorder.Wrap(base, nil, nil)}
	client.CloseIdleConnections()
	require.True(t, base.idleClosed)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.test/data", nil)
	require.NoError(t, err)
	canceler, ok := client.Transport.(interface{ CancelRequest(*http.Request) })
	require.True(t, ok)
	canceler.CancelRequest(req)
	require.Same(t, req, base.canceled)
}

type stubCallsTransport struct {
	response   *http.Response
	err        error
	request    *http.Request
	idleClosed bool
	canceled   *http.Request
}

func (t *stubCallsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.request = req
	return t.response, t.err
}

func (t *stubCallsTransport) CloseIdleConnections() { t.idleClosed = true }
func (t *stubCallsTransport) CancelRequest(req *http.Request) {
	t.canceled = req
}
