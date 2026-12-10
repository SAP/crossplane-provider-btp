package providerconfig

import (
	"context"
	"errors"
	"testing"
	"time"

	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	accountbeta "github.com/sap/crossplane-provider-btp/apis/account/v1beta1"
	internalopts "github.com/sap/crossplane-provider-btp/internal/controller/options"
	controllertest "github.com/sap/crossplane-provider-btp/internal/controller/test"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

func TestManagedMetricOptionsStateSetup(t *testing.T) {
	gvk := accountbeta.CloudManagementGroupVersionKind
	listGVK := gvk.GroupVersion().WithKind(gvk.Kind + "List")
	state := statemetrics.NewMRStateMetrics()
	addErr := errors.New("test Add failure")
	for _, tc := range []struct {
		name     string
		list     runtime.Object
		interval time.Duration
		wantErr  string
	}{
		{name: "zero interval", interval: 0, wantErr: "poll interval must be positive"},
		{name: "missing list", interval: time.Minute, wantErr: "resolve managed list"},
		{name: "wrong list type", list: &metav1.PartialObjectMetadataList{}, interval: time.Minute, wantErr: "does not implement resource.ManagedList"},
		{name: "manager add failure", list: &accountbeta.CloudManagementList{}, interval: time.Minute, wantErr: addErr.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if tc.list != nil {
				scheme.AddKnownTypeWithName(listGVK, tc.list)
			}
			m := &rejectRunnableManager{Manager: fake.Manager{Scheme: scheme}, err: addErr}
			o := internalopts.CrossplaneOptions{Options: xpcontroller.Options{
				Logger:        logging.NewNopLogger(),
				MetricOptions: &xpcontroller.MetricOptions{MRStateMetrics: state, PollStateMetricInterval: tc.interval},
			}}
			_, err := managedMetricOptions(m, o, gvk, nil)
			require.ErrorContains(t, err, tc.wantErr)
			require.ErrorContains(t, err, listGVK.String())
			if tc.wantErr == addErr.Error() {
				require.ErrorIs(t, err, addErr)
			}
		})
	}
}

type rejectRunnableManager struct {
	fake.Manager
	err error
}

func (m *rejectRunnableManager) Add(manager.Runnable) error { return m.err }

func TestManagedStateRecorderRunsAndStops(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, accountbeta.AddToScheme(scheme))
	listed := make(chan client.ObjectList, 1)
	m := &controllertest.Manager{Manager: fake.Manager{Scheme: scheme, Client: &test.MockClient{
		MockScheme: test.NewMockSchemeFn(scheme),
		MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
			select {
			case listed <- list:
			default:
			}
			return nil
		},
	}}}
	o := internalopts.CrossplaneOptions{Options: xpcontroller.Options{
		Logger: logging.NewNopLogger(),
		MetricOptions: &xpcontroller.MetricOptions{
			MRStateMetrics: statemetrics.NewMRStateMetrics(), PollStateMetricInterval: time.Millisecond,
		},
	}}
	_, err := managedMetricOptions(m, o, accountbeta.CloudManagementGroupVersionKind, nil)
	require.NoError(t, err)
	require.Len(t, m.StateRecorders, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.StateRecorders[0].Start(ctx) }()
	select {
	case list := <-listed:
		require.IsType(t, &accountbeta.CloudManagementList{}, list)
	case <-ctx.Done():
		t.Fatal("state recorder did not list managed resources")
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("state recorder did not stop after cancellation")
	}
}
