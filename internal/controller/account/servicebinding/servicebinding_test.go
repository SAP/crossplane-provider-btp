package servicebinding

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal"
	servicebindingclient "github.com/sap/crossplane-provider-btp/internal/clients/account/servicebinding"
	"github.com/sap/crossplane-provider-btp/internal/controller/providerconfig"
	"github.com/sap/crossplane-provider-btp/internal/tracking"
	tracking_test "github.com/sap/crossplane-provider-btp/internal/tracking/test"
)

var (
	errMockTracking = errors.New("mock tracking error")
)

// Mock TF Connector
var _ servicebindingclient.TfConnector = &MockTfConnector{}

type MockTfConnector struct {
	connectErr error
	external   managed.ExternalClient
}

func (m *MockTfConnector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) {
	if m.connectErr != nil {
		return nil, m.connectErr
	}
	if m.external != nil {
		return m.external, nil
	}
	return &MockExternalClient{}, nil
}

// Mock Key Rotator
var _ servicebindingclient.KeyRotator = &MockKeyRotator{}

type MockKeyRotator struct {
	hasExpiredKeysResult           bool
	validateRotationSettingsCalled bool
	retireBindingResult            bool
	deleteDueKeysResult            []*v1alpha1.RetiredSBResource
	deleteDueKeysErr               error
	deleteRetiredKeysErr           error
	acceptRevocationResult         int
}

func (m *MockKeyRotator) HasExpiredKeys(cr *v1alpha1.ServiceBinding) bool {
	return m.hasExpiredKeysResult
}

func (m *MockKeyRotator) ValidateRotationSettings(cr *v1alpha1.ServiceBinding) {
	m.validateRotationSettingsCalled = true
}

func (m *MockKeyRotator) NeedRetirement(cr *v1alpha1.ServiceBinding) bool {
	return m.retireBindingResult
}

func (m *MockKeyRotator) RetireBinding(cr *v1alpha1.ServiceBinding) bool {
	return m.retireBindingResult
}

func (m *MockKeyRotator) DeleteDueKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) ([]*v1alpha1.RetiredSBResource, error) {
	if m.deleteDueKeysErr != nil {
		return nil, m.deleteDueKeysErr
	}
	return m.deleteDueKeysResult, nil
}

func (m *MockKeyRotator) DeleteRetiredKeys(ctx context.Context, cr *v1alpha1.ServiceBinding) error {
	return m.deleteRetiredKeysErr
}

func (m *MockKeyRotator) AcceptRevocation(cr *v1alpha1.ServiceBinding) int {
	return m.acceptRevocationResult
}

// Mock External Client (for TF Connector)
type MockExternalClient struct {
	observeErr error
	createErr  error
	updateErr  error
	deleteErr  error
}

func (m *MockExternalClient) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	return managed.ExternalObservation{}, m.observeErr
}

func (m *MockExternalClient) Create(ctx context.Context, mg resource.Managed) (managed.ExternalCreation, error) {
	return managed.ExternalCreation{}, m.createErr
}

func (m *MockExternalClient) Update(ctx context.Context, mg resource.Managed) (managed.ExternalUpdate, error) {
	return managed.ExternalUpdate{}, m.updateErr
}

func (m *MockExternalClient) Delete(ctx context.Context, mg resource.Managed) (managed.ExternalDelete, error) {
	return managed.ExternalDelete{}, m.deleteErr
}

func (m *MockExternalClient) Disconnect(ctx context.Context) error {
	return nil
}

// Mock Tracker for testing tracking errors
type MockTracker struct {
	trackErr      error
	deleteBlocked bool
}

func (m *MockTracker) Track(ctx context.Context, mg resource.Managed) error {
	return m.trackErr
}

func (m *MockTracker) SetConditions(ctx context.Context, mg resource.Managed) {}

func (m *MockTracker) DeleteShouldBeBlocked(mg resource.Managed) bool {
	return m.deleteBlocked
}

type noOpLegacyTracker struct{}

func (n *noOpLegacyTracker) Track(ctx context.Context, mg providerconfig.LegacyManaged) error {
	return nil
}

func (m *MockTracker) ResolveSource(ctx context.Context, ru providerv1alpha1.ResourceUsage) (*metav1.PartialObjectMetadata, error) {
	return nil, nil
}

func (m *MockTracker) ResolveTarget(ctx context.Context, ru providerv1alpha1.ResourceUsage) (*metav1.PartialObjectMetadata, error) {
	return nil, nil
}

// Mock ServiceBindingClient for testing main controller logic
var _ servicebindingclient.ServiceBindingClientInterface = &MockServiceBindingClient{}

// MockServiceBindingClientFactory is a test implementation of ServiceBindingClientFactory
type MockServiceBindingClientFactory struct {
	Client servicebindingclient.ServiceBindingClientInterface
	Error  error

	// Capture calls for verification
	CreateClientCalls []CreateClientCall
}

type CreateClientCall struct {
	CR                 *v1alpha1.ServiceBinding
	TargetName         string
	TargetExternalName string
}

func (f *MockServiceBindingClientFactory) CreateClient(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) (servicebindingclient.ServiceBindingClientInterface, error) {
	// Capture the call for verification
	f.CreateClientCalls = append(f.CreateClientCalls, CreateClientCall{
		CR:                 cr,
		TargetName:         targetName,
		TargetExternalName: targetExternalName,
	})

	if f.Error != nil {
		return nil, f.Error
	}
	return f.Client, nil
}

// Reset clears the captured calls
func (f *MockServiceBindingClientFactory) Reset() {
	f.CreateClientCalls = nil
}

type MockServiceBindingClient struct {
	observation  managed.ExternalObservation
	observations []managed.ExternalObservation
	creation     managed.ExternalCreation
	update       managed.ExternalUpdate
	deletion     managed.ExternalDelete
	tfResource   *v1alpha1.SubaccountServiceBinding
	observeErr   error
	createErr    error
	updateErr    error
	deleteErr    error
}

func (m *MockServiceBindingClient) Create(ctx context.Context) (string, managed.ExternalCreation, error) {
	if m.createErr != nil {
		return "", managed.ExternalCreation{}, m.createErr
	}
	// Generate mock UUID-like external name
	externalName := "12345678-1234-5678-9abc-123456789012" // Mock UUID
	return externalName, m.creation, nil
}

func (m *MockServiceBindingClient) Delete(ctx context.Context) (managed.ExternalDelete, error) {
	if m.deleteErr != nil {
		return managed.ExternalDelete{}, m.deleteErr
	}
	return m.deletion, nil
}

func (m *MockServiceBindingClient) Update(ctx context.Context) (managed.ExternalUpdate, error) {
	if m.updateErr != nil {
		return managed.ExternalUpdate{}, m.updateErr
	}
	return m.update, nil
}

func (m *MockServiceBindingClient) Observe(ctx context.Context) (managed.ExternalObservation, *v1alpha1.SubaccountServiceBinding, error) {
	if m.observeErr != nil {
		return managed.ExternalObservation{}, nil, m.observeErr
	}
	if len(m.observations) > 0 {
		observation := m.observations[0]
		m.observations = m.observations[1:]
		return observation, m.tfResource, nil
	}
	return m.observation, m.tfResource, nil
}

// Test Connect method - This is the main test that validates our dependency injection implementation
func TestConnect(t *testing.T) {
	type fields struct {
		tfConnectorErr   error
		clientFactoryErr error
		keyRotatorErr    error
		trackingErr      error
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err            error
		externalExists bool
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"WrongResourceType": {
			reason: "should return error for wrong resource type",
			fields: fields{},
			args: args{
				mg: &v1alpha1.ServiceInstance{}, // Wrong type
			},
			want: want{
				err: errors.New(errNotServiceBinding),
			},
		},
		"TrackingError": {
			reason: "should return error when tracking fails",
			fields: fields{
				trackingErr: errMockTracking,
			},
			args: args{
				mg: expectedServiceBinding(),
			},
			want: want{
				err: errMockTracking,
			},
		},
		"Success": {
			reason: "should successfully create external client",
			fields: fields{},
			args: args{
				mg: expectedServiceBinding(),
			},
			want: want{
				err:            nil,
				externalExists: true,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Store original functions
			originalTfConnectorFn := newTfConnectorFn
			originalKeyRotatorFn := newSBKeyRotatorFn

			// Set up mocks
			newTfConnectorFn = func(kube kubeclient.Client) servicebindingclient.TfConnector {
				return &MockTfConnector{connectErr: tc.fields.tfConnectorErr}
			}

			newSBKeyRotatorFn = func(bindingDeleter servicebindingclient.BindingDeleter) servicebindingclient.KeyRotator {
				if tc.fields.keyRotatorErr != nil {
					panic(tc.fields.keyRotatorErr) // Simulate creation failure
				}
				return &MockKeyRotator{}
			}

			// Create mock factory
			mockFactory := &MockServiceBindingClientFactory{
				Client: &MockServiceBindingClient{},
				Error:  tc.fields.clientFactoryErr,
			}

			// Restore original functions after test
			defer func() {
				newTfConnectorFn = originalTfConnectorFn
				newSBKeyRotatorFn = originalKeyRotatorFn
			}()

			// Set up connector
			var tracker tracking.ReferenceResolverTracker = tracking_test.NoOpReferenceResolverTracker{}
			if tc.fields.trackingErr != nil {
				tracker = &MockTracker{trackErr: tc.fields.trackingErr}
			}

			c := connector{
				kube:              &test.MockClient{},
				usage:             &noOpLegacyTracker{},
				resourcetracker:   tracker,
				clientFactory:     mockFactory,
				newSBKeyRotatorFn: newSBKeyRotatorFn,
			}

			// Handle panics from mock creation failures
			defer func() {
				if r := recover(); r != nil {
					if tc.fields.keyRotatorErr != nil && r == tc.fields.keyRotatorErr {
						// Expected panic, convert to error for test
						if diff := cmp.Diff(tc.want.err, tc.fields.keyRotatorErr, test.EquateErrors()); diff != "" {
							t.Errorf("\n%s\nc.Connect(...): -want error, +got error:\n%s\n", tc.reason, diff)
						}
						return
					}
					panic(r) // Re-panic if unexpected
				}
			}()

			got, err := c.Connect(context.Background(), tc.args.mg)

			if tc.want.externalExists && got == nil {
				t.Errorf("expected external client, got nil")
			}

			// Check error expectations with better error handling
			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\nc.Connect(...): expected error, got nil\n", tc.reason)
				} else {
					// Check if the error message contains the expected text
					expectedMsg := tc.want.err.Error()
					gotMsg := err.Error()
					if !containsError(gotMsg, expectedMsg) {
						t.Errorf("\n%s\nc.Connect(...): expected error containing %q, got %q\n", tc.reason, expectedMsg, gotMsg)
					}
				}
			} else if err != nil {
				t.Errorf("\n%s\nc.Connect(...): expected no error, got %v\n", tc.reason, err)
			}
		})
	}
}

// Test helper function validation
func TestServiceBindingHelpers(t *testing.T) {
	t.Run("expectedServiceBinding creates valid CR", func(t *testing.T) {
		cr := expectedServiceBinding()

		if cr == nil {
			t.Errorf("expectedServiceBinding() returned nil")
			return
		}

		// Should create an empty ServiceBinding by default
		if cr.Name != "" || len(cr.GetAnnotations()) > 0 {
			t.Errorf("expectedServiceBinding() should create empty CR by default")
		}
	})

	t.Run("withMetadata sets external name and annotations", func(t *testing.T) {
		annotations := map[string]string{"test": "value"}
		cr := expectedServiceBinding(
			withMetadata("a1b2c3d4-0000-4000-8000-000000000001", annotations),
		)

		if meta.GetExternalName(cr) != "a1b2c3d4-0000-4000-8000-000000000001" {
			t.Errorf("withMetadata() failed to set external name, got: %s", meta.GetExternalName(cr))
		}

		if cr.GetAnnotations()["test"] != "value" {
			t.Errorf("withMetadata() failed to set annotations")
		}
	})

	t.Run("withConditions sets status conditions", func(t *testing.T) {
		cr := expectedServiceBinding(
			withConditions(xpv1.Available(), xpv1.Creating()),
		)

		if len(cr.Status.Conditions) != 2 {
			t.Errorf("withConditions() failed to set conditions")
		}
	})
}

// Test parseIso8601Date function
func TestParseIso8601Date(t *testing.T) {
	cases := map[string]struct {
		reason string
		input  string
		want   string // Expected formatted time
		err    error
	}{
		"ValidDate": {
			reason: "should parse valid ISO8601 date",
			input:  "2023-01-15T10:30:00Z",
			want:   "2023-01-15T10:30:00Z",
		},
		"ValidDateWithTimezone": {
			reason: "should parse valid ISO8601 date with timezone",
			input:  "2023-01-15T10:30:00+0200",
			want:   "2023-01-15T08:30:00Z", // Converted to UTC
		},
		"InvalidDate": {
			reason: "should return error for invalid date",
			input:  "invalid-date",
			err:    errors.New("parsing time"),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := parseIso8601Date(tc.input)

			if tc.err != nil {
				if err == nil {
					t.Errorf("\n%s\nparseIso8601Date(...): expected error, got nil\n", tc.reason)
				}
				return
			}

			if err != nil {
				t.Errorf("\n%s\nparseIso8601Date(...): unexpected error: %v\n", tc.reason, err)
				return
			}

			// Convert to UTC for comparison if we expect UTC
			gotTime := got.Time
			if strings.HasSuffix(tc.want, "Z") {
				gotTime = gotTime.UTC()
			}
			gotStr := gotTime.Format("2006-01-02T15:04:05Z07:00")
			if gotStr != tc.want {
				t.Errorf("\n%s\nparseIso8601Date(...): want %s, got %s\n", tc.reason, tc.want, gotStr)
			}
		})
	}
}

// Helper functions for building test ServiceBinding CRs
func expectedServiceBinding(opts ...func(*v1alpha1.ServiceBinding)) *v1alpha1.ServiceBinding {
	cr := &v1alpha1.ServiceBinding{}

	// Apply each option to modify the CR
	for _, opt := range opts {
		opt(cr)
	}

	return cr
}

// Essential helper functions for ServiceBinding test construction

func withMetadata(externalName string, annotations map[string]string) func(*v1alpha1.ServiceBinding) {
	return func(cr *v1alpha1.ServiceBinding) {
		if annotations != nil {
			cr.SetAnnotations(annotations)
		}
		if externalName != "" {
			meta.SetExternalName(cr, externalName)
		}
	}
}

func withConditions(conditions ...xpv1.Condition) func(*v1alpha1.ServiceBinding) {
	return func(cr *v1alpha1.ServiceBinding) {
		cr.Status.Conditions = conditions
	}
}

func mustMarshalJSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Test Observe method - This validates the main observation logic
func TestObserve(t *testing.T) {
	type fields struct {
		clientFactory ServiceBindingClientFactory
		keyRotator    servicebindingclient.KeyRotator
		tracker       *MockTracker
		kube          *test.MockClient
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err error
		o   managed.ExternalObservation
		cr  *v1alpha1.ServiceBinding // Expected complete CR after observe
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"WrongResourceType": {
			reason: "should return error for wrong resource type",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: &v1alpha1.ServiceInstance{}, // Wrong type
			},
			want: want{
				err: errors.New(errNotServiceBinding),
			},
		},
		"InvalidExternalNameUUID": {
			reason: "should return error when external-name is set but not a valid UUID",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("not-a-uuid", nil),
				),
			},
			want: want{
				err: errors.New("external-name is not a valid UUID"),
				cr: expectedServiceBinding(
					withMetadata("not-a-uuid", nil),
				),
			},
		},
		"InvalidExternalNameUUIDWhileDeleting": {
			reason: "should skip UUID validation while the CR is being deleted so the finalizer can clear",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists: false,
						},
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("not-a-uuid", nil),
					func(cr *v1alpha1.ServiceBinding) { cr.SetDeletionTimestamp(&metav1.Time{Time: metav1.Now().Time}) },
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists: false,
				},
			},
		},
		"ClientObserveError": {
			reason: "should return error when client observe fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observeErr: errors.New("client observe error"),
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
			want: want{
				err: errors.New("client observe error"),
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
		},
		"ResourceNotExists": {
			reason: "should return ResourceExists=false when resource doesn't exist",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists: false,
						},
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists: false,
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
		},
		"ResourceExistsNotUpToDate": {
			reason: "should return ResourceUpToDate=false when resource needs update",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"key": []byte("value"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube:    &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"key": []byte("value"),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
		},
		"ResourceUpToDateButExpiredKeys": {
			reason: "should return ResourceUpToDate=false when resource has expired keys",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: true,
							ConnectionDetails: managed.ConnectionDetails{
								"key": []byte("value"),
							},
						},
						tfResource: &v1alpha1.SubaccountServiceBinding{
							ObjectMeta: metav1.ObjectMeta{
								Annotations: map[string]string{
									"crossplane.io/external-name": "a1b2c3d4-0000-4000-8000-000000000001",
								},
							},
							Status: v1alpha1.SubaccountServiceBindingStatus{
								AtProvider: v1alpha1.SubaccountServiceBindingObservation{
									ID:    internal.Ptr("test-id"),
									State: internal.Ptr("succeeded"),
								},
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: true, // Has expired keys
				},
				tracker: &MockTracker{},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false, // Should be false due to expired keys
					ConnectionDetails: managed.ConnectionDetails{
						"key": []byte("value"),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", map[string]string{"crossplane.io/external-name": "a1b2c3d4-0000-4000-8000-000000000001"}), // External name gets set from tfResource
					withConditions(xpv1.Available()), // Available condition gets set
					func(cr *v1alpha1.ServiceBinding) {
						// AtProvider gets updated with tfResource data
						cr.Status.AtProvider.ID = "test-id"
						cr.Status.AtProvider.State = internal.Ptr("succeeded")
					},
				),
			},
		},
		"ResourceUpToDateNoExpiredKeys": {
			reason: "should return ResourceUpToDate=true when resource is current and no expired keys",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: true,
							ConnectionDetails: managed.ConnectionDetails{
								"key": []byte("value"),
							},
						},
						tfResource: &v1alpha1.SubaccountServiceBinding{
							ObjectMeta: metav1.ObjectMeta{
								Annotations: map[string]string{
									"crossplane.io/external-name": "tf-external-uuid-123",
								},
							},
							Status: v1alpha1.SubaccountServiceBindingStatus{
								AtProvider: v1alpha1.SubaccountServiceBindingObservation{
									ID:           internal.Ptr("tf-binding-id-456"),
									Name:         internal.Ptr("tf-binding-name-789"),
									Ready:        internal.Ptr(true),
									State:        internal.Ptr("succeeded"),
									CreatedDate:  internal.Ptr("2023-10-21T10:30:00Z"),
									LastModified: internal.Ptr("2023-10-21T15:45:00Z"),
									Parameters:   internal.Ptr(`{"param1":"value1","param2":"value2"}`),
								},
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
					retireBindingResult:  false,
				},
				tracker: &MockTracker{},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: true,
					ConnectionDetails: managed.ConnectionDetails{
						"key": []byte("value"),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("tf-external-uuid-123", map[string]string{"crossplane.io/external-name": "tf-external-uuid-123"}), // External name gets set from tfResource
					withConditions(xpv1.Available()), // Available condition gets set when State="succeeded"
					func(cr *v1alpha1.ServiceBinding) {
						// All AtProvider fields should be populated from tfResource via updateServiceBindingFromTfResource
						cr.Status.AtProvider.ID = "tf-binding-id-456"
						cr.Status.AtProvider.Name = "tf-binding-name-789"
						cr.Status.AtProvider.Ready = internal.Ptr(true)
						cr.Status.AtProvider.State = internal.Ptr("succeeded")
						cr.Status.AtProvider.Parameters = internal.Ptr(`{"param1":"value1","param2":"value2"}`)
						// CreatedDate and LastModified should be parsed from ISO8601 to metav1.Time
						createdTime, _ := time.Parse(time.RFC3339, "2023-10-21T10:30:00Z")
						cr.Status.AtProvider.CreatedDate = &metav1.Time{Time: createdTime}
						lastModifiedTime, _ := time.Parse(time.RFC3339, "2023-10-21T15:45:00Z")
						cr.Status.AtProvider.LastModified = &metav1.Time{Time: lastModifiedTime}
					},
				),
			},
		},
		"SAPFormatEnrichesConnectionDetails": {
			reason: "should enrich connection details when secretFormat is sap-kubernetes",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"url":       []byte("https://api.example.com"),
								"client_id": []byte("admin"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key kubeclient.ObjectKey, obj kubeclient.Object) error {
						if si, ok := obj.(*v1alpha1.ServiceInstance); ok {
							si.Spec.ForProvider.Name = "my-instance"
							si.Spec.ForProvider.OfferingName = "xsuaa"
							si.Spec.ForProvider.PlanName = "application"
							si.Status.AtProvider.ID = "instance-guid-123"
							return nil
						}
						return errors.New("unexpected Get call")
					},
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
					},
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"url":           []byte("https://api.example.com"),
						"client_id":     []byte("admin"),
						"type":          []byte("xsuaa"),
						"label":         []byte("xsuaa"),
						"plan":          []byte("application"),
						"instance_name": []byte("my-instance"),
						"instance_guid": []byte("instance-guid-123"),
						"tags":          []byte("[]"),
						".metadata": mustMarshalJSON(secretMetadata{
							MetaDataProperties: []secretMetadataProperty{
								{Name: "instance_name", Format: "text"},
								{Name: "instance_guid", Format: "text"},
								{Name: "plan", Format: "text"},
								{Name: "label", Format: "text"},
								{Name: "type", Format: "text"},
								{Name: "tags", Format: "json"},
							},
							CredentialProperties: []secretMetadataProperty{
								{Name: "client_id", Format: "text"},
								{Name: "url", Format: "text"},
							},
						}),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
					},
				),
			},
		},
		"SAPFormatNoRefGracefulDegradation": {
			reason: "should return unenriched details when secretFormat is sap-kubernetes but no ServiceInstanceRef",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"url": []byte("https://api.example.com"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube:    &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
						// No ServiceInstanceRef set
					},
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"url": []byte("https://api.example.com"),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
					},
				),
			},
		},
		"DefaultFormatNoEnrichment": {
			reason: "should not enrich connection details when secretFormat is empty",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"url": []byte("https://api.example.com"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube:    &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
						// No SecretFormat set
					},
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"url": []byte("https://api.example.com"),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
					},
				),
			},
		},
		"SAPFormatWithSecretKey": {
			reason: "should bundle credentials under secretKey and mark container:true in .metadata",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"attribute.credentials": []byte(`{"clientid":"x","clientsecret":"y","url":"https://api.example.com"}`),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, key kubeclient.ObjectKey, obj kubeclient.Object) error {
						if si, ok := obj.(*v1alpha1.ServiceInstance); ok {
							si.Spec.ForProvider.Name = "my-instance"
							si.Spec.ForProvider.OfferingName = "destination"
							si.Spec.ForProvider.PlanName = "lite"
							si.Status.AtProvider.ID = "instance-guid-123"
							return nil
						}
						return errors.New("unexpected Get call")
					},
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
						sk := "credentials"
						cr.Spec.SecretKey = &sk
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
					},
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"credentials":   []byte(`{"clientid":"x","clientsecret":"y","url":"https://api.example.com"}`),
						"type":          []byte("destination"),
						"label":         []byte("destination"),
						"plan":          []byte("lite"),
						"instance_name": []byte("my-instance"),
						"instance_guid": []byte("instance-guid-123"),
						"tags":          []byte("[]"),
						".metadata": mustMarshalJSON(secretMetadata{
							MetaDataProperties: []secretMetadataProperty{
								{Name: "instance_name", Format: "text"},
								{Name: "instance_guid", Format: "text"},
								{Name: "plan", Format: "text"},
								{Name: "label", Format: "text"},
								{Name: "type", Format: "text"},
								{Name: "tags", Format: "json"},
							},
							CredentialProperties: []secretMetadataProperty{
								{Name: "credentials", Format: "json", Container: true},
							},
						}),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.SecretFormat = "sap-kubernetes"
						sk := "credentials"
						cr.Spec.SecretKey = &sk
						cr.Spec.ForProvider.ServiceInstanceRef = &xpv1.Reference{Name: "my-si"}
					},
				),
			},
		},
		"SecretKeyWithoutSAPFormat": {
			reason: "should bundle credentials under secretKey without metadata when no secretFormat",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: false,
							ConnectionDetails: managed.ConnectionDetails{
								"attribute.credentials": []byte(`{"clientid":"x","url":"https://api"}`),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
				},
				tracker: &MockTracker{},
				kube:    &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						sk := "credentials"
						cr.Spec.SecretKey = &sk
					},
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists:   true,
					ResourceUpToDate: false,
					ConnectionDetails: managed.ConnectionDetails{
						"credentials": []byte(`{"clientid":"x","url":"https://api"}`),
					},
				},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						sk := "credentials"
						cr.Spec.SecretKey = &sk
					},
				),
			},
		},
		"RetireBindingTriggered": {
			reason: "should return ResourceExists=false when a retirement of the active binding is pending",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						observation: managed.ExternalObservation{
							ResourceExists:   true,
							ResourceUpToDate: true,
							ConnectionDetails: managed.ConnectionDetails{
								"key": []byte("value"),
							},
						},
						tfResource: &v1alpha1.SubaccountServiceBinding{
							ObjectMeta: metav1.ObjectMeta{
								Annotations: map[string]string{
									"crossplane.io/external-name": "retire-test-external-name",
								},
							},
							Status: v1alpha1.SubaccountServiceBindingStatus{
								AtProvider: v1alpha1.SubaccountServiceBindingObservation{
									ID:    internal.Ptr("test-id"),
									State: internal.Ptr("succeeded"),
								},
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{
					hasExpiredKeysResult: false,
					retireBindingResult:  true, // Triggers retirement
				},
				tracker: &MockTracker{},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withPendingRetirement("retire-test-external-name"),
				),
			},
			want: want{
				o: managed.ExternalObservation{
					ResourceExists: false, // Should be false due to retirement
				},
				cr: expectedServiceBinding(
					withMetadata("retire-test-external-name", map[string]string{"crossplane.io/external-name": "retire-test-external-name"}), // External name gets set from tfResource
					withConditions(xpv1.Available()), // Available condition gets set
					func(cr *v1alpha1.ServiceBinding) {
						// AtProvider gets updated with tfResource data
						cr.Status.AtProvider.ID = "test-id"
						cr.Status.AtProvider.State = internal.Ptr("succeeded")
					},
					withPendingRetirement("retire-test-external-name"),
				),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				kube:          tc.fields.kube,
				clientFactory: tc.fields.clientFactory,
				keyRotator:    tc.fields.keyRotator,
				tracker:       tc.fields.tracker,
				client:        tc.fields.clientFactory.(*MockServiceBindingClientFactory).Client,
			}

			got, err := e.Observe(context.Background(), tc.args.mg)

			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\ne.Observe(...): expected error, got nil\n", tc.reason)
				} else {
					expectedMsg := tc.want.err.Error()
					gotMsg := err.Error()
					if !containsError(gotMsg, expectedMsg) {
						t.Errorf("\n%s\ne.Observe(...): expected error containing %q, got %q\n", tc.reason, expectedMsg, gotMsg)
					}
				}
			} else if err != nil {
				t.Errorf("\n%s\ne.Observe(...): expected no error, got %v\n", tc.reason, err)
			}

			if diff := cmp.Diff(tc.want.o, got); diff != "" {
				t.Errorf("\n%s\ne.Observe(...): -want, +got:\n%s\n", tc.reason, diff)
			}

			// Verify the entire CR state
			if tc.want.cr != nil {
				cr, ok := tc.args.mg.(*v1alpha1.ServiceBinding)
				if !ok {
					t.Fatalf("expected *v1alpha1.ServiceBinding, got %T", tc.args.mg)
				}
				if diff := cmp.Diff(tc.want.cr, cr); diff != "" {
					t.Errorf("\n%s\nCR mismatch (-want, +got):\n%s\n", tc.reason, diff)
				}
			}
		})
	}
}

// withPendingRetirement records the binding id as retired, so a retirement of
// the active binding with that external-name is pending.
func withPendingRetirement(id string) func(*v1alpha1.ServiceBinding) {
	return func(cr *v1alpha1.ServiceBinding) {
		cr.Status.RetiredKeys = append(cr.Status.RetiredKeys, &v1alpha1.RetiredSBResource{ID: id})
	}
}

// Test Create method - This validates the main creation logic
func TestCreate(t *testing.T) {
	type fields struct {
		clientFactory ServiceBindingClientFactory
		keyRotator    servicebindingclient.KeyRotator
		kube          *test.MockClient
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err error
		cr  *v1alpha1.ServiceBinding // Expected complete CR after creation
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"WrongResourceType": {
			reason: "should return error for wrong resource type",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: &v1alpha1.ServiceInstance{}, // Wrong type
			},
			want: want{
				err: errors.New(errNotServiceBinding),
			},
		},
		"ClientCreateError": {
			reason: "should return error when client create fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Error: errors.New("client construction error"),
				},
				keyRotator: &MockKeyRotator{},
				kube:       &test.MockClient{MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil)},
			},
			args: args{
				mg: expectedServiceBinding(
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New("client construction error"),
				cr: expectedServiceBinding(
					withConditions(xpv1.Creating()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						// The non-rotated name is persisted to status before the create.
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"SuccessWithoutRotation": {
			reason: "should create successfully when rotation is disabled",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						creation: managed.ExternalCreation{
							ConnectionDetails: managed.ConnectionDetails{
								"test-key": []byte("test-value"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{},
				kube: &test.MockClient{
					MockPatch:        test.NewMockPatchFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: nil, // Should succeed with new factory pattern
				cr: expectedServiceBinding(
					withMetadata("12345678-1234-5678-9abc-123456789012", map[string]string{
						"crossplane.io/external-name": "12345678-1234-5678-9abc-123456789012",
					}), // External name gets set after successful creation
					withConditions(xpv1.Creating()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						// The stable name and the active binding are recorded in status.
						cr.Status.AtProvider.Name = "test-binding"
						cr.Status.AtProvider.ID = "12345678-1234-5678-9abc-123456789012"
						cr.Status.AtProvider.CreatedDate = internal.Ptr(metav1.Now())
					},
				),
			},
		},
		"SuccessWithRotationPersistsName": {
			reason: "on a successful rotated create the suffixed name is persisted to status.atProvider.name",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						creation: managed.ExternalCreation{
							ConnectionDetails: managed.ConnectionDetails{
								"test-key": []byte("test-value"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{},
				kube: &test.MockClient{
					MockUpdate:       test.NewMockUpdateFn(nil),
					MockPatch:        test.NewMockPatchFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
					},
				),
			},
			want: want{
				err: nil,
				cr: expectedServiceBinding(
					withMetadata("12345678-1234-5678-9abc-123456789012", map[string]string{
						"crossplane.io/external-name": "12345678-1234-5678-9abc-123456789012",
					}),
					withConditions(xpv1.Creating()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
						// The rotated name (base + deterministic suffix) is persisted to status.
						cr.Status.AtProvider.Name = "test-binding-fixed1"
						// The new active binding is recorded in status.
						cr.Status.AtProvider.ID = "12345678-1234-5678-9abc-123456789012"
						cr.Status.AtProvider.CreatedDate = internal.Ptr(metav1.Now())
					},
				),
			},
		},
		"SuccessWithRotation": {
			reason: "should create successfully when rotation is enabled",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						creation: managed.ExternalCreation{
							ConnectionDetails: managed.ConnectionDetails{
								"test-key": []byte("test-value"),
							},
						},
					},
					Error: errors.New("mock: client creation not supported in current test architecture"),
				},
				keyRotator: &MockKeyRotator{},
				kube: &test.MockClient{
					MockUpdate:       test.NewMockUpdateFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("old-external-name-uuid", map[string]string{servicebindingclient.ForceRotationKey: "true"}),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
						// Simulate existing status from previous binding (before rotation)
						cr.Status.AtProvider.ID = "old-binding-id"
						cr.Status.AtProvider.Name = "test-binding-old123"
						cr.Status.AtProvider.State = internal.Ptr("succeeded")
						cr.Status.AtProvider.Ready = internal.Ptr(true)
					},
				),
			},
			want: want{
				err: errors.New("mock: client creation not supported in current test architecture"),
				cr: expectedServiceBinding(
					withMetadata("old-external-name-uuid", map[string]string{
						servicebindingclient.ForceRotationKey:      "true",
						servicebindingclient.PendingBindingNameKey: "test-binding-fixed1",
					}),
					withConditions(xpv1.Creating()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
						// commitCreateName persists the freshly committed rotation name to status
						// before the factory error aborts the create; the stale old name is replaced.
						cr.Status.AtProvider.ID = "old-binding-id"
						cr.Status.AtProvider.Name = "test-binding-fixed1"
						cr.Status.AtProvider.State = internal.Ptr("succeeded")
						cr.Status.AtProvider.Ready = internal.Ptr(true)
						// Other fields remain as they were
						cr.Status.AtProvider.CreatedDate = nil
						cr.Status.AtProvider.LastModified = nil
					},
				),
			},
		},
		"SuccessRemovesForceRotationAnnotation": {
			// Regression test for the rotation create-deadlock: the metadata persist
			// must set external-name and remove the force-rotation annotation.
			reason: "should set external-name and remove the force-rotation annotation via patch",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						creation: managed.ExternalCreation{
							ConnectionDetails: managed.ConnectionDetails{
								"test-key": []byte("test-value"),
							},
						},
					},
				},
				keyRotator: &MockKeyRotator{},
				kube: &test.MockClient{
					MockUpdate:       test.NewMockUpdateFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
					// The removal must serialize as an explicit null; a marshalled
					// Update would drop the key and leave the annotation set.
					MockPatch: func(_ context.Context, obj kubeclient.Object, p kubeclient.Patch, _ ...kubeclient.PatchOption) error {
						data, err := p.Data(obj)
						if err != nil {
							t.Fatalf("patch data: %v", err)
						}
						if !strings.Contains(string(data), `"`+servicebindingclient.ForceRotationKey+`":null`) {
							t.Errorf("patch must delete %q via null, got: %s", servicebindingclient.ForceRotationKey, data)
						}
						if !strings.Contains(string(data), `"`+servicebindingclient.PendingBindingNameKey+`":null`) {
							t.Errorf("patch must delete %q via null, got: %s", servicebindingclient.PendingBindingNameKey, data)
						}
						return nil
					},
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("", map[string]string{servicebindingclient.ForceRotationKey: "true"}),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
					},
				),
			},
			want: want{
				err: nil,
				cr: expectedServiceBinding(
					withMetadata("12345678-1234-5678-9abc-123456789012", map[string]string{
						"crossplane.io/external-name": "12345678-1234-5678-9abc-123456789012",
						// ForceRotationKey must be gone after the patch.
					}),
					withConditions(xpv1.Creating()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Spec.ForProvider.Name = "test-binding"
						cr.Spec.Rotation = &v1alpha1.RotationParameters{
							Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 24},
						}
						cr.Status.AtProvider.Name = "test-binding-fixed1"
						cr.Status.AtProvider.ID = "12345678-1234-5678-9abc-123456789012"
						cr.Status.AtProvider.CreatedDate = internal.Ptr(metav1.Now())
					},
				),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				kube:          tc.fields.kube,
				clientFactory: tc.fields.clientFactory,
				keyRotator:    tc.fields.keyRotator,
				// Deterministic suffix so rotation cases have a stable pending name.
				nameGenerator: func(base string) string { return base + "-fixed1" },
			}

			got, err := e.Create(context.Background(), tc.args.mg)

			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\ne.Create(...): expected error, got nil\n", tc.reason)
				} else {
					expectedMsg := tc.want.err.Error()
					gotMsg := err.Error()
					if !containsError(gotMsg, expectedMsg) {
						t.Errorf("\n%s\ne.Create(...): expected error containing %q, got %q\n", tc.reason, expectedMsg, gotMsg)
					}
				}
			} else if err != nil {
				t.Errorf("\n%s\ne.Create(...): expected no error, got %v\n", tc.reason, err)
			}

			if tc.want.err == nil {
				expectedCreation := tc.fields.clientFactory.(*MockServiceBindingClientFactory).Client.(*MockServiceBindingClient).creation
				if diff := cmp.Diff(expectedCreation, got); diff != "" {
					t.Errorf("\n%s\ne.Create(...): -want creation, +got creation:\n%s\n", tc.reason, diff)
				}
			}

			// Check final CR state - simple want/got comparison
			if tc.want.cr != nil {
				cr, ok := tc.args.mg.(*v1alpha1.ServiceBinding)
				if !ok {
					t.Fatalf("expected *v1alpha1.ServiceBinding, got %T", tc.args.mg)
				}
				// createdDate is set to now by Create; accept it within a second.
				approxTime := cmp.Comparer(func(a, b *metav1.Time) bool {
					if a == nil || b == nil {
						return a == b
					}
					return a.Sub(b.Time).Abs() < time.Second
				})
				if diff := cmp.Diff(tc.want.cr, cr, approxTime); diff != "" {
					t.Errorf("\n%s\nCR mismatch (-want, +got):\n%s\n", tc.reason, diff)
				}
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	type fields struct {
		clientFactory ServiceBindingClientFactory
		keyRotator    servicebindingclient.KeyRotator
		kube          *test.MockClient
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err error
		u   managed.ExternalUpdate   // Expected update result
		cr  *v1alpha1.ServiceBinding // Expected complete CR after update
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"WrongResourceType": {
			reason: "should return error for wrong resource type",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: &v1alpha1.ServiceInstance{}, // Wrong type
			},
			want: want{
				err: errors.New(errNotServiceBinding),
			},
		},
		"DeleteDueKeysError": {
			reason: "should return error when deleting due keys fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{
					deleteDueKeysErr: errors.New("delete due keys error"),
				},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New("delete due keys error"),
				u:   managed.ExternalUpdate{},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"SuccessWithEmptyRetiredKeys": {
			reason: "should update successfully with no retired keys",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{
					deleteDueKeysResult: []*v1alpha1.RetiredSBResource{},
				},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				u: managed.ExternalUpdate{},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
						cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{}
					},
				),
			},
		},
		"SuccessWithRetiredKeys": {
			reason: "should update successfully with retired keys",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{
					deleteDueKeysResult: []*v1alpha1.RetiredSBResource{
						{
							ID:   "retired-id-1",
							Name: "retired-binding-1",
						},
					},
				},
				kube: &test.MockClient{
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				u: managed.ExternalUpdate{},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
						cr.Status.RetiredKeys = []*v1alpha1.RetiredSBResource{
							{
								ID:   "retired-id-1",
								Name: "retired-binding-1",
							},
						}
					},
				),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				kube:          tc.fields.kube,
				clientFactory: tc.fields.clientFactory,
				keyRotator:    tc.fields.keyRotator,
				client:        tc.fields.clientFactory.(*MockServiceBindingClientFactory).Client,
			}

			got, err := e.Update(context.Background(), tc.args.mg)

			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\ne.Update(...): expected error, got nil\n", tc.reason)
				} else {
					expectedMsg := tc.want.err.Error()
					gotMsg := err.Error()
					if !containsError(gotMsg, expectedMsg) {
						t.Errorf("\n%s\ne.Update(...): expected error containing %q, got %q\n", tc.reason, expectedMsg, gotMsg)
					}
				}
			} else if err != nil {
				t.Errorf("\n%s\ne.Update(...): expected no error, got %v\n", tc.reason, err)
			}

			// Simple diff comparison for update result
			if diff := cmp.Diff(tc.want.u, got); diff != "" {
				t.Errorf("\n%s\ne.Update(...): -want, +got:\n%s\n", tc.reason, diff)
			}

			if tc.want.cr != nil {
				cr, ok := tc.args.mg.(*v1alpha1.ServiceBinding)
				if !ok {
					t.Fatalf("expected *v1alpha1.ServiceBinding, got %T", tc.args.mg)
				}
				if diff := cmp.Diff(tc.want.cr, cr); diff != "" {
					t.Errorf("\n%s\nCR mismatch (-want, +got):\n%s\n", tc.reason, diff)
				}
			}
		})
	}
}

func TestDelete(t *testing.T) {
	type fields struct {
		clientFactory ServiceBindingClientFactory
		keyRotator    servicebindingclient.KeyRotator
		tracker       *MockTracker
		kube          *test.MockClient
	}

	type args struct {
		mg resource.Managed
	}

	type want struct {
		err error
		d   managed.ExternalDelete   // Expected deletion result
		cr  *v1alpha1.ServiceBinding // Expected complete CR after deletion
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"WrongResourceType": {
			reason: "should return error for wrong resource type",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				tracker:    &MockTracker{},
				kube:       &test.MockClient{},
			},
			args: args{
				mg: &v1alpha1.ServiceInstance{}, // Wrong type
			},
			want: want{
				err: errors.New(errNotServiceBinding),
				d:   managed.ExternalDelete{}, // Empty deletion result on error
			},
		},
		"DeleteBlockedByDependencies": {
			reason: "should return error when delete is blocked by dependencies",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{},
				tracker: &MockTracker{
					deleteBlocked: true,
				},
				kube: &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New(providerv1alpha1.ErrResourceInUse),
				d:   managed.ExternalDelete{}, // Empty deletion result on error
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withConditions(xpv1.Deleting()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"DeleteRetiredKeysError": {
			reason: "should return error when deleting retired keys fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{},
				},
				keyRotator: &MockKeyRotator{
					deleteRetiredKeysErr: errors.New("delete retired keys error"),
				},
				tracker: &MockTracker{
					deleteBlocked: false,
				},
				kube: &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New("delete retired keys error"),
				d:   managed.ExternalDelete{}, // Empty deletion result on error
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withConditions(xpv1.Deleting()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"ClientDeleteError": {
			reason: "should return error when client delete fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						deleteErr:   errors.New("client delete error"),
						observation: managed.ExternalObservation{ResourceExists: true},
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker: &MockTracker{
					deleteBlocked: false,
				},
				kube: &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New("client delete error"),
				d:   managed.ExternalDelete{}, // Empty deletion result on error
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withConditions(xpv1.Deleting()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"DeleteVerificationFails": {
			reason: "should return error when the binding still exists after destroy (silent no-op destroy)",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						// Destroy reports success, but read-back still sees the resource.
						deletion:    managed.ExternalDelete{},
						observation: managed.ExternalObservation{ResourceExists: true},
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker: &MockTracker{
					deleteBlocked: false,
				},
				kube: &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				err: errors.New(errVerifyBinding),
				d:   managed.ExternalDelete{},
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withConditions(xpv1.Deleting()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
		"SuccessfulDelete": {
			reason: "should delete successfully",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						deletion: managed.ExternalDelete{},
					},
				},
				keyRotator: &MockKeyRotator{},
				tracker: &MockTracker{
					deleteBlocked: false,
				},
				kube: &test.MockClient{},
			},
			args: args{
				mg: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
			want: want{
				d: managed.ExternalDelete{}, // Expected deletion result
				cr: expectedServiceBinding(
					withMetadata("a1b2c3d4-0000-4000-8000-000000000001", nil),
					withConditions(xpv1.Deleting()),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := external{
				kube:          tc.fields.kube,
				clientFactory: tc.fields.clientFactory,
				keyRotator:    tc.fields.keyRotator,
				tracker:       tc.fields.tracker,
				client:        tc.fields.clientFactory.(*MockServiceBindingClientFactory).Client,
			}

			got, err := e.Delete(context.Background(), tc.args.mg)

			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\ne.Delete(...): expected error, got nil\n", tc.reason)
				} else {
					expectedMsg := tc.want.err.Error()
					gotMsg := err.Error()
					if !containsError(gotMsg, expectedMsg) {
						t.Errorf("\n%s\ne.Delete(...): expected error containing %q, got %q\n", tc.reason, expectedMsg, gotMsg)
					}
				}
			} else if err != nil {
				t.Errorf("\n%s\ne.Delete(...): expected no error, got %v\n", tc.reason, err)
			}

			// Simple diff comparison for deletion result
			if diff := cmp.Diff(tc.want.d, got); diff != "" {
				t.Errorf("\n%s\ne.Delete(...): -want, +got:\n%s\n", tc.reason, diff)
			}

			if tc.want.cr != nil {
				cr, ok := tc.args.mg.(*v1alpha1.ServiceBinding)
				if !ok {
					t.Fatalf("expected *v1alpha1.ServiceBinding, got %T", tc.args.mg)
				}
				if diff := cmp.Diff(tc.want.cr, cr); diff != "" {
					t.Errorf("\n%s\nCR mismatch (-want, +got):\n%s\n", tc.reason, diff)
				}
			}
		})
	}
}

// Helper function to check if an error message contains the expected text
func containsError(got, expected string) bool {
	// For tracking errors, we expect the error to be wrapped
	if expected == "mock tracking error" {
		return strings.Contains(got, expected)
	}
	return strings.Contains(got, expected)
}

func TestDeleteBinding(t *testing.T) {
	type fields struct {
		clientFactory ServiceBindingClientFactory
	}

	type args struct {
		cr                 *v1alpha1.ServiceBinding
		targetName         string
		targetExternalName string
	}

	type want struct {
		err                error
		createClientCalls  int  // number of CreateClient calls (2 = destroy + verify)
		originalCrModified bool // Verify original CR is not modified
	}

	cases := map[string]struct {
		reason string
		fields fields
		args   args
		want   want
	}{
		"SuccessfulDelete": {
			reason: "should destroy then verify the binding is gone",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						deletion: managed.ExternalDelete{},
						observations: []managed.ExternalObservation{
							{ResourceExists: true}, {ResourceExists: false},
						},
					},
				},
			},
			args: args{
				cr: expectedServiceBinding(
					withMetadata("test-binding", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
				targetName:         "retired-binding-1",
				targetExternalName: "retired-id-1",
			},
			want: want{
				err:                nil,
				createClientCalls:  2,
				originalCrModified: false,
			},
		},
		"DestroyClientCreationError": {
			reason: "should return error when the destroy-phase client creation fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Error: errors.New("client creation error"),
				},
			},
			args: args{
				cr: expectedServiceBinding(
					withMetadata("test-binding", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
				targetName:         "retired-binding-1",
				targetExternalName: "retired-id-1",
			},
			want: want{
				err:                errors.New(errDestroyBinding),
				createClientCalls:  1,
				originalCrModified: false,
			},
		},
		"DeleteError": {
			reason: "should return error when the destroy operation fails",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						deleteErr:   errors.New("delete error"),
						observation: managed.ExternalObservation{ResourceExists: true},
					},
				},
			},
			args: args{
				cr: expectedServiceBinding(
					withMetadata("test-binding", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
				targetName:         "retired-binding-1",
				targetExternalName: "retired-id-1",
			},
			want: want{
				err:                errors.New("delete error"),
				createClientCalls:  1, // destroy; verify not reached
				originalCrModified: false,
			},
		},
		"VerificationStillExists": {
			reason: "should return error when read-back shows the binding still exists (silent no-op destroy)",
			fields: fields{
				clientFactory: &MockServiceBindingClientFactory{
					Client: &MockServiceBindingClient{
						deletion:    managed.ExternalDelete{},
						observation: managed.ExternalObservation{ResourceExists: true},
					},
				},
			},
			args: args{
				cr: expectedServiceBinding(
					withMetadata("test-binding", nil),
					func(cr *v1alpha1.ServiceBinding) {
						cr.Status.AtProvider.Name = "test-binding"
					},
				),
				targetName:         "retired-binding-1",
				targetExternalName: "retired-id-1",
			},
			want: want{
				err:                errors.New(errVerifyBinding),
				createClientCalls:  2,
				originalCrModified: false,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Store original CR state for comparison
			originalCR := tc.args.cr.DeepCopy()

			e := external{
				clientFactory: tc.fields.clientFactory,
			}

			err := e.DeleteBinding(context.Background(), tc.args.cr, tc.args.targetName, tc.args.targetExternalName)

			// Check error
			if tc.want.err != nil {
				if err == nil {
					t.Errorf("\n%s\ne.DeleteBinding(...): expected error, got nil\n", tc.reason)
				} else if !containsError(err.Error(), tc.want.err.Error()) {
					t.Errorf("\n%s\ne.DeleteBinding(...): expected error containing %q, got %q\n", tc.reason, tc.want.err.Error(), err.Error())
				}
			} else if err != nil {
				t.Errorf("\n%s\ne.DeleteBinding(...): expected no error, got %v\n", tc.reason, err)
			}

			if mockFactory, ok := tc.fields.clientFactory.(*MockServiceBindingClientFactory); ok {
				if len(mockFactory.CreateClientCalls) != tc.want.createClientCalls {
					t.Errorf("\n%s\nExpected %d CreateClient calls, got %d\n", tc.reason, tc.want.createClientCalls, len(mockFactory.CreateClientCalls))
				}

				// Verify target names on the first (destroy) call.
				if len(mockFactory.CreateClientCalls) > 0 {
					if mockFactory.CreateClientCalls[0].TargetName != tc.args.targetName {
						t.Errorf("\n%s\nExpected targetName %q, got %q\n",
							tc.reason, tc.args.targetName, mockFactory.CreateClientCalls[0].TargetName)
					}
					if mockFactory.CreateClientCalls[0].TargetExternalName != tc.args.targetExternalName {
						t.Errorf("\n%s\nExpected targetExternalName %q, got %q\n",
							tc.reason, tc.args.targetExternalName, mockFactory.CreateClientCalls[0].TargetExternalName)
					}
				}
			}

			// Verify original CR was not modified.
			originalHasDeletionTimestamp := originalCR.GetDeletionTimestamp() != nil
			currentHasDeletionTimestamp := tc.args.cr.GetDeletionTimestamp() != nil

			if originalHasDeletionTimestamp != currentHasDeletionTimestamp {
				if !tc.want.originalCrModified {
					t.Errorf("\n%s\nOriginal CR was modified: expected originalCrModified=%v, but deletion timestamp changed from %v to %v\n",
						tc.reason, tc.want.originalCrModified, originalHasDeletionTimestamp, currentHasDeletionTimestamp)
				}
			}
		})
	}
}
