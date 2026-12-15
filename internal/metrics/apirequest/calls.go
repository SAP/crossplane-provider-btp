package apirequest

import (
	"fmt"
	"net/http"
	"strconv"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// API identifies an instrumented BTP API family, not a host or endpoint.
type API string

const (
	BTPCLI              API = "btp-cli"
	CISAccounts         API = "cis-accounts"
	CISEntitlements     API = "cis-entitlements"
	CISProvisioning     API = "cis-provisioning"
	CISSaaSProvisioning API = "cis-saas-provisioning"
	ServiceManager      API = "service-manager"
	XSUAA               API = "xsuaa"
	Destination         API = "destination"
	CF                  API = "cf"
)

func (a API) valid() bool {
	switch a {
	case BTPCLI, CISAccounts, CISEntitlements, CISProvisioning, CISSaaSProvisioning, ServiceManager, XSUAA, Destination, CF:
		return true
	default:
		return false
	}
}

// CallsRecorder owns the counter for HTTP responses received by BTP clients.
type CallsRecorder struct {
	counter *prometheus.CounterVec
}

var defaultCalls atomic.Pointer[CallsRecorder]

// NewCallsRecorder creates and registers an isolated calls counter.
func NewCallsRecorder(reg prometheus.Registerer) (*CallsRecorder, error) {
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "btp_api_calls_total",
		Help: "HTTP responses received by BTP API clients, by API family, call type and effective HTTP status.",
	}, []string{"api", "type", "status"})
	if err := reg.Register(counter); err != nil {
		return nil, fmt.Errorf("register BTP API calls counter: %w", err)
	}
	return &CallsRecorder{counter: counter}, nil
}

// SwapCallsRecorder installs a registered process-wide recorder and returns the
// previous one so tests can restore it. A nil recorder disables counting.
func SwapCallsRecorder(recorder *CallsRecorder) *CallsRecorder {
	return defaultCalls.Swap(recorder)
}

// WrapCalls instruments base using the process-wide recorder, if installed.
// Install this below OAuth and retry middleware, once per HTTP exchange.
func WrapCalls(base http.RoundTripper, api API, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int) http.RoundTripper {
	return wrapCalls(base, api, isLogin, effectiveStatus, defaultCalls.Load)
}

// Wrap instruments base using this recorder. A nil isLogin treats all calls as
// requests. A nil effectiveStatus or an invalid override uses the outer status.
func (r *CallsRecorder) Wrap(base http.RoundTripper, api API, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int) http.RoundTripper {
	return wrapCalls(base, api, isLogin, effectiveStatus, func() *CallsRecorder { return r })
}

func wrapCalls(base http.RoundTripper, api API, isLogin func(*http.Request) bool, effectiveStatus func(*http.Response) int, recorder func() *CallsRecorder) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if !api.valid() {
		return base
	}
	return &callsTransport{forwarder: forwarder{base}, api: api, classifier: classifier{isLogin: isLogin, effectiveStatus: effectiveStatus}, recorder: recorder}
}

type callsTransport struct {
	forwarder
	api API
	classifier
	recorder func() *CallsRecorder
}

func (t *callsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := t.recorder()
	resp, err := t.base.RoundTrip(req)
	if recorder == nil || resp == nil {
		return resp, err
	}
	if callType, status, ok := t.classify(req, resp); ok {
		recorder.counter.WithLabelValues(string(t.api), callType, strconv.Itoa(status)).Inc()
	}
	return resp, err
}

// classifier derives call type and effective status for every BTP API metric
// that labels responses, so counts and latency agree on each exchange.
type classifier struct {
	isLogin         func(*http.Request) bool
	effectiveStatus func(*http.Response) int
}

// classify returns "login" or "request" and the effective status: a valid
// override, else the outer status. ok is false without a valid status.
func (c classifier) classify(req *http.Request, resp *http.Response) (callType string, status int, ok bool) {
	status = resp.StatusCode
	if c.effectiveStatus != nil {
		if override := c.effectiveStatus(resp); validStatus(override) {
			status = override
		}
	}
	if !validStatus(status) {
		return "", 0, false
	}
	callType = "request"
	if c.isLogin != nil && c.isLogin(req) {
		callType = "login"
	}
	return callType, status, true
}

func validStatus(status int) bool { return status >= 100 && status <= 599 }

// forwarder passes connection control through to the wrapped transport, so
// instrumentation doesn't hide it from http.Client.
type forwarder struct {
	base http.RoundTripper
}

func (f forwarder) CloseIdleConnections() {
	if base, ok := f.base.(interface{ CloseIdleConnections() }); ok {
		base.CloseIdleConnections()
	}
}

// CancelRequest forwards cancellation for legacy transports. New transports
// use the request context, which RoundTrip passes through unchanged.
func (f forwarder) CancelRequest(req *http.Request) {
	if base, ok := f.base.(interface{ CancelRequest(*http.Request) }); ok {
		base.CancelRequest(req)
	}
}
