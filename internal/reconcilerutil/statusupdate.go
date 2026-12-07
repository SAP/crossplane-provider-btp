package reconcilerutil

import (
	"context"
	"time"

	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// UpdateStatusWithRetry attempts to update the status of a managed resource with exponential
// backoff retry logic. On conflict errors it re-fetches the object and re-applies the mutate
// function before retrying. The mutate function is expected to modify the object's status based
// on its current state.
func UpdateStatusWithRetry[T client.Object](ctx context.Context, kube client.Client, cr T, maxRetries int, mutate func(T) error) error {
	var lastErr error

	for i := 0; i < maxRetries; i++ {
		if i > 0 {
			if err := RetryBackoff(ctx, i); err != nil {
				return errors.Wrap(err, "status update cancelled")
			}

			// Re-fetch to resolve resource version conflicts before retrying
			if err := kube.Get(ctx, types.NamespacedName{Name: cr.GetName(), Namespace: cr.GetNamespace()}, cr); err != nil {
				return errors.Wrap(err, "re-fetch before status retry failed")
			}
		}

		if err := mutate(cr); err != nil {
			return errors.Wrap(err, "mutate function failed")
		}

		lastErr = kube.Status().Update(ctx, cr)
		if lastErr == nil {
			return nil
		}
		if !kerrors.IsConflict(lastErr) {
			return errors.Wrap(lastErr, "status update failed")
		}
	}

	return errors.Wrap(lastErr, "status update failed after retries")
}

// RetryBackoff waits before retry attempt (1 for the first retry): 100ms,
// doubled for every further attempt. It returns ctx.Err() if ctx is done
// first.
func RetryBackoff(ctx context.Context, attempt int) error {
	select {
	case <-time.After(time.Duration(100*(1<<uint(attempt-1))) * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
