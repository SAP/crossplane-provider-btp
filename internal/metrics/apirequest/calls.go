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
	return &callsTransport{base: base, api: api, isLogin: isLogin, effectiveStatus: effectiveStatus, recorder: recorder}
}

type callsTransport struct {
	base            http.RoundTripper
	api             API
	isLogin         func(*http.Request) bool
	effectiveStatus func(*http.Response) int
	recorder        func() *CallsRecorder
}

func (t *callsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	recorder := t.recorder()
	resp, err := t.base.RoundTrip(req)
	if recorder == nil || resp == nil {
		return resp, err
	}

	status := resp.StatusCode
	if t.effectiveStatus != nil {
		if override := t.effectiveStatus(resp); validStatus(override) {
			status = override
		}
	}
	if validStatus(status) {
		callType := "request"
		if t.isLogin != nil && t.isLogin(req) {
			callType = "login"
		}
		recorder.counter.WithLabelValues(string(t.api), callType, strconv.Itoa(status)).Inc()
	}
	return resp, err
}

func validStatus(status int) bool { return status >= 100 && status <= 599 }

func (t *callsTransport) CloseIdleConnections() {
	if base, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		base.CloseIdleConnections()
	}
}

// CancelRequest forwards cancellation for legacy transports. New transports
// use the request context, which RoundTrip passes through unchanged.
func (t *callsTransport) CancelRequest(req *http.Request) {
	if base, ok := t.base.(interface{ CancelRequest(*http.Request) }); ok {
		base.CancelRequest(req)
	}
}
