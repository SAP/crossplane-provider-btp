// Package options provides controller options helpers for controllers in this provider.
package options

import (
	"time"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/sap/crossplane-provider-btp/internal/controller/pollinterval"
	"github.com/sap/crossplane-provider-btp/internal/metrics/asynccompletion"
	"github.com/sap/crossplane-provider-btp/internal/metrics/externaloperation"
	pollmetrics "github.com/sap/crossplane-provider-btp/internal/metrics/pollinterval"
	"github.com/sap/crossplane-provider-btp/internal/metrics/reconciledeferral"
	"github.com/sap/crossplane-provider-btp/internal/metrics/referenceresolution"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// RuntimeOptionsGenerator abstracts the generation of controller-runtime options from native xp options and upjet options
type RuntimeOptionsGenerator interface {
	ForControllerRuntime() crcontroller.Options
	ForControllerRuntimeWithBackoff() crcontroller.Options
}

var _ RuntimeOptionsGenerator = CrossplaneOptions{}

// CrossplaneOptions is a wrapper for adding more configuration on top of default xp controller options
type CrossplaneOptions struct {
	xpcontroller.Options

	ExternalOperations          *externaloperation.Recorder
	PollIntervals               *pollmetrics.Recorder
	ReconcileRateLimitDeferrals *reconciledeferral.Recorder
	BackoffBase                 time.Duration
	BackoffMax                  time.Duration
	AsyncCompletion             *asynccompletion.Recorder
	ReferenceResolution         *referenceresolution.Recorder
	ReconcileTimeout            time.Duration
	PollJitterPercentage        uint
	PollMax                     time.Duration
	PollMaxAfter                time.Duration
}

// ForControllerRuntime returns default controller-runtime options. Its basically just an alias.
func (co CrossplaneOptions) ForControllerRuntime() crcontroller.Options {
	return co.Options.ForControllerRuntime()
}

// ForControllerRuntimeWithBackoff returns controller-runtime options with an exponential backoff rate limiter.
func (co CrossplaneOptions) ForControllerRuntimeWithBackoff() crcontroller.Options {
	return withBackoff(co.MaxConcurrentReconciles, co.BackoffBase, co.BackoffMax)
}

var _ RuntimeOptionsGenerator = UpjetOptions{}

// UpjetOptions is a wrapper for adding more configuration on top of upjet controller options
type UpjetOptions struct {
	tjcontroller.Options

	ExternalOperations          *externaloperation.Recorder
	PollIntervals               *pollmetrics.Recorder
	ReconcileRateLimitDeferrals *reconciledeferral.Recorder
	BackoffBase                 time.Duration
	BackoffMax                  time.Duration
	PollJitterPercentage        uint
	PollMax                     time.Duration
	PollMaxAfter                time.Duration
}

// ForControllerRuntime returns default controller-runtime options. Its basically just an alias.
func (co UpjetOptions) ForControllerRuntime() crcontroller.Options {
	return co.Options.ForControllerRuntime()
}

// ForControllerRuntimeWithBackoff returns controller-runtime options with an exponential backoff rate limiter.
func (co UpjetOptions) ForControllerRuntimeWithBackoff() crcontroller.Options {
	return withBackoff(co.MaxConcurrentReconciles, co.BackoffBase, co.BackoffMax)
}

// ManagedRateLimiter records managed reconcile deferrals from the shared limiter.
func (co CrossplaneOptions) ManagedRateLimiter(name string) ratelimiter.RateLimiter {
	return co.ReconcileRateLimitDeferrals.Wrap(name, co.GlobalRateLimiter)
}

// ManagedRateLimiter records managed reconcile deferrals from the shared limiter.
func (co UpjetOptions) ManagedRateLimiter(name string) ratelimiter.RateLimiter {
	return co.ReconcileRateLimitDeferrals.Wrap(name, co.GlobalRateLimiter)
}

// PollReconcilerOptions returns the provider-wide poll-interval floor and hook.
func (co CrossplaneOptions) PollReconcilerOptions(kind string) []managed.ReconcilerOption {
	return pollReconcilerOptions(co.pollConfig(), kind, co.PollIntervals)
}

// PollReconcilerOptions returns the provider-wide poll-interval floor and hook.
func (co UpjetOptions) PollReconcilerOptions(kind string) []managed.ReconcilerOption {
	return pollReconcilerOptions(co.pollConfig(), kind, co.PollIntervals)
}

// WithExternalConnector installs c with the adaptive-poll reset on Update and
// records calls at the managed boundary under the public Kubernetes kind.
func (co CrossplaneOptions) WithExternalConnector(kind string, c managed.ExternalConnector) managed.ReconcilerOption {
	c = withAdaptivePollReset(co.pollConfig(), c)
	if co.ExternalOperations != nil {
		c = co.ExternalOperations.Wrap(kind, c)
	}
	return managed.WithExternalConnector(c)
}

// WithExternalConnector installs c with the adaptive-poll reset on Update and
// records calls at the managed boundary under the public Kubernetes kind.
func (co UpjetOptions) WithExternalConnector(kind string, c managed.ExternalConnector) managed.ReconcilerOption {
	c = withAdaptivePollReset(co.pollConfig(), c)
	if co.ExternalOperations != nil {
		c = co.ExternalOperations.Wrap(kind, c)
	}
	return managed.WithExternalConnector(c)
}

func (co CrossplaneOptions) pollConfig() pollinterval.Config {
	return pollinterval.Config{Poll: co.PollInterval, PollMax: co.PollMax, PollMaxAfter: co.PollMaxAfter, JitterPercentage: co.PollJitterPercentage}
}

func (co UpjetOptions) pollConfig() pollinterval.Config {
	return pollinterval.Config{Poll: co.PollInterval, PollMax: co.PollMax, PollMaxAfter: co.PollMaxAfter, JitterPercentage: co.PollJitterPercentage}
}

// withBackoff replicates xp's default ForControllerRuntime(), adding back an exponential backoff rate limiter.
func withBackoff(maxConcurrentReconciles int, backoffBase, backoffMax time.Duration) crcontroller.Options {
	recoverPanic := true
	return crcontroller.Options{
		MaxConcurrentReconciles: maxConcurrentReconciles,
		RateLimiter:             workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](backoffBase, backoffMax),
		RecoverPanic:            &recoverPanic,
		// opt out of the priority queue introduced with controller-runtime v0.25.0
		UsePriorityQueue: ptr.To(false),
	}
}

// pollReconcilerOptions floors the poll-interval annotation and installs the
// adaptive poll hook.
func pollReconcilerOptions(c pollinterval.Config, kind string, recorder *pollmetrics.Recorder) []managed.ReconcilerOption {
	var observe pollinterval.Observer
	if recorder != nil {
		observe = func(reason pollinterval.Reason, delay time.Duration) {
			recorder.Observe(kind, string(reason), delay)
		}
	}
	return []managed.ReconcilerOption{
		managed.WithMinPollInterval(pollinterval.MinPollInterval),
		managed.WithPollIntervalHook(pollinterval.NewHook(c, observe)),
	}
}

// withAdaptivePollReset adds the poll reset only when adaptive polling is
// enabled, so default flags leave Synced timestamps exactly as before.
func withAdaptivePollReset(c pollinterval.Config, ec managed.ExternalConnector) managed.ExternalConnector {
	if c.AdaptivePollEnabled() {
		return pollinterval.WithPollResetOnUpdate(ec)
	}
	return ec
}
