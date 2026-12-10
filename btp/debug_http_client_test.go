package btp

import (
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/sap/crossplane-provider-btp/internal/metrics/apirequest"
)

func TestWrapOAuthAPITransport(t *testing.T) {
	// Changes the package logger; do not run in parallel.
	synctest.Test(t, func(t *testing.T) {
		originalLogger := log
		t.Cleanup(func() { SetLogger(originalLogger) })
		SetLogger(logging.NewNopLogger())

		const payload = "synthetic payload"
		body := &slowResponseBody{Reader: strings.NewReader(payload)}
		base := attemptRoundTripper(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "Bearer synthetic-token", req.Header.Get("Authorization"))
			time.Sleep(125 * time.Millisecond)
			resp := attemptResponse(req, http.StatusOK, "")
			resp.Body = body
			return resp, nil
		})
		debugger := &RoundTripDebugger{base: &base}
		token := &oauth2.Token{AccessToken: "synthetic-token"}
		oauth := &oauth2.Transport{Source: oauth2.StaticTokenSource(token), Base: debugger}
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		redirect := errors.New("synthetic redirect policy")
		shared := &http.Client{Transport: oauth, Jar: jar, Timeout: time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error { return redirect }}

		reg := prometheus.NewRegistry()
		recorder := apirequest.NewDurationRecorder()
		require.NoError(t, recorder.Register(reg))
		private := WrapOAuthAPITransport(shared, func(base http.RoundTripper) http.RoundTripper {
			require.Same(t, debugger.base, base)
			return recorder.Wrap(base, "test", func(*http.Request) string { return "test_operation" })
		})
		require.NotSame(t, shared, private)
		require.Same(t, jar, private.Jar)
		require.Equal(t, shared.Timeout, private.Timeout)
		require.ErrorIs(t, private.CheckRedirect(nil, nil), redirect)
		require.Same(t, oauth, shared.Transport)
		require.Same(t, debugger, oauth.Base)
		require.Same(t, &base, debugger.base)

		start := time.Now()
		resp, err := private.Transport.RoundTrip(httptest.NewRequest(http.MethodGet, "https://api.example/route", nil))
		require.NoError(t, err)
		require.Equal(t, 2125*time.Millisecond, time.Since(start))
		require.True(t, body.started)
		require.True(t, body.closed)
		buffered, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, payload, string(buffered))

		families, err := reg.Gather()
		require.NoError(t, err)
		require.Len(t, families, 1)
		require.Len(t, families[0].GetMetric(), 1)
		histogram := families[0].GetMetric()[0].GetHistogram()
		require.Equal(t, uint64(1), histogram.GetSampleCount())
		require.Equal(t, 0.125, histogram.GetSampleSum())
	})

	t.Run("non-OAuth client", func(t *testing.T) {
		shared := &http.Client{}
		private := WrapOAuthAPITransport(shared, func(http.RoundTripper) http.RoundTripper {
			t.Fatal("must not wrap outside OAuth")
			return nil
		})
		require.Same(t, shared, private)
	})
}
