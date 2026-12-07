package servicebindingclient

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	"github.com/sap/crossplane-provider-btp/internal"
)

var (
	errMockInstanceDelete = errors.New("mock instance delete error")
)

func TestSBKeyRotator_RetireBinding(t *testing.T) {
	now := time.Now()
	pastTime := now.Add(-2 * time.Hour)
	futureTime := now.Add(2 * time.Hour)

	tests := []struct {
		name     string
		cr       *v1alpha1.ServiceBinding
		want     bool
		wantKeys int
	}{
		{
			name: "ForceRotation_NewRetirement",
			cr: &v1alpha1.ServiceBinding{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						ForceRotationKey: "true",
					},
				},
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour * 24},
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 6},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:   "current-id",
						Name: "current-name",
					},
				},
			},
			want:     true,
			wantKeys: 1,
		},
		{
			name: "ForceRotation_AlreadyRetired",
			cr: &v1alpha1.ServiceBinding{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						ForceRotationKey: "true",
					},
				},
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour * 24},
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 6},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:   "current-id",
						Name: "current-name",
					},
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "current-id",
							Name:         "current-name",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{Time: time.Now().Add(-time.Hour)},
							DeletionDate: &metav1.Time{Time: time.Now().Add(time.Hour)},
						},
					},
				},
			},
			want:     true,
			wantKeys: 0, // No new keys should be added since it's already retired
		},
		{
			name: "RotationDue_NewRetirement",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour * 24},
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:          "current-id",
						Name:        "current-name",
						CreatedDate: &metav1.Time{Time: pastTime},
					},
				},
			},
			want:     true,
			wantKeys: 1,
		},
		{
			name: "RotationNotDue",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour * 24},
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour * 4},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:          "current-id",
						Name:        "current-name",
						CreatedDate: &metav1.Time{Time: futureTime},
					},
				},
			},
			want:     false,
			wantKeys: 0,
		},
		{
			name: "NoRotationConfig",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:   "current-id",
						Name: "current-name",
					},
				},
			},
			want:     false,
			wantKeys: 0,
		},
		{
			name: "InvalidCreatedDate",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour * 24},
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:          "current-id",
						Name:        "current-name",
						CreatedDate: nil, // invalid date case
					},
				},
			},
			want:     false,
			wantKeys: 0,
		},
		{
			name: "ForceRotation_NoTTL",
			cr: &v1alpha1.ServiceBinding{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						ForceRotationKey: "true",
					},
				},
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{
						ID:   "current-id",
						Name: "current-name",
					},
				},
			},
			want:     true,
			wantKeys: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewSBKeyRotator(nil)
			originalRetiredKeys := len(tt.cr.Status.RetiredKeys)

			got := r.RetireBinding(tt.cr)

			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantKeys, len(tt.cr.Status.RetiredKeys)-originalRetiredKeys)

			if got && tt.wantKeys > 0 {
				// CreatedDate should be preserved when it exists
				if tt.name == "RotationDue_NewRetirement" {
					assert.NotNil(t, tt.cr.Status.AtProvider.CreatedDate)
				}

				retiredKey := tt.cr.Status.RetiredKeys[len(tt.cr.Status.RetiredKeys)-1]
				assert.Equal(t, "current-id", retiredKey.ID)
				assert.Equal(t, "current-name", retiredKey.Name)

				if tt.name == "ForceRotation_NoTTL" {
					assert.NotNil(t, retiredKey.DeletionDate)
					assert.WithinDuration(t, time.Now().Add(DefaultRetiredBindingRetention), retiredKey.DeletionDate.Time, time.Second)
				}
			}
		})
	}
}

func TestSBKeyRotator_HasExpiredKeys(t *testing.T) {
	now := time.Now()
	expiredTime := now.Add(-2 * time.Hour)
	validTime := now.Add(-30 * time.Minute)

	tests := []struct {
		name             string
		cr               *v1alpha1.ServiceBinding
		want             bool
		wantDeletionDate *time.Time
	}{
		{
			name: "HasExpiredKeys",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "expired-key",
							Name:         "expired-name",
							CreatedDate:  metav1.Time{Time: expiredTime},
							RetiredDate:  metav1.Time{Time: expiredTime},
							DeletionDate: &metav1.Time{Time: expiredTime.Add(30 * time.Minute)},
						},
					},
				},
			},
			want: true,
		},
		{
			name: "NoExpiredKeys",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "valid-key",
							Name:         "valid-name",
							CreatedDate:  metav1.Time{Time: validTime},
							RetiredDate:  metav1.Time{Time: time.Now()},
							DeletionDate: &metav1.Time{Time: time.Now().Add(30 * time.Minute)},
						},
					},
				},
			},
			want: false,
		},
		{
			name: "NoRetiredKeys",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					AtProvider: v1alpha1.ServiceBindingObservation{},
				},
			},
			want: false,
		},
		{
			name: "NoTTLConfig",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "some-key",
							Name:         "some-name",
							CreatedDate:  metav1.Time{Time: expiredTime},
							RetiredDate:  metav1.Time{Time: expiredTime},
							DeletionDate: nil, // Will be updated by the new logic
						},
					},
				},
			},
			want: false,
		},
		{
			name: "InvalidCreatedDate",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "invalid-key",
							Name:         "invalid-name",
							CreatedDate:  metav1.Time{}, // invalid date case
							RetiredDate:  metav1.Time{}, // invalid date case
							DeletionDate: nil,           // Will be updated by the new logic
						},
					},
				},
			},
			want: false,
		},
		{
			name: "NoTTL_RetiredWithinRetention",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:          "retired-key",
							Name:        "retired-name",
							RetiredDate: metav1.Time{Time: now.Add(-47 * time.Hour)},
						},
					},
				},
			},
			want:             false,
			wantDeletionDate: internal.Ptr(now.Add(-47 * time.Hour).Add(48 * time.Hour)),
		},
		{
			name: "NoTTL_RetiredBeyondRetention",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:          "retired-key",
							Name:        "retired-name",
							RetiredDate: metav1.Time{Time: now.Add(-49 * time.Hour)},
						},
					},
				},
			},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewSBKeyRotator(nil)
			got := r.HasExpiredKeys(tt.cr)
			assert.Equal(t, tt.want, got)
			if tt.wantDeletionDate != nil {
				assert.NotNil(t, tt.cr.Status.RetiredKeys[0].DeletionDate)
				assert.True(t, tt.wantDeletionDate.Equal(tt.cr.Status.RetiredKeys[0].DeletionDate.Time),
					"DeletionDate = %s, want %s", tt.cr.Status.RetiredKeys[0].DeletionDate.Time, *tt.wantDeletionDate)
			}
		})
	}
}

func TestSBKeyRotator_DeleteExpiredKeys(t *testing.T) {
	now := time.Now()
	expiredTime := now.Add(-2 * time.Hour)
	validTime := now.Add(-30 * time.Minute)

	tests := []struct {
		name                string
		cr                  *v1alpha1.ServiceBinding
		mockDeleter         BindingDeleter
		wantNewKeysCount    int
		wantErr             bool
		wantDeleteCallCount int
	}{
		{
			name: "DeleteExpiredKeysSuccessfully",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "expired-key",
							Name:         "expired-name",
							CreatedDate:  metav1.Time{Time: expiredTime},
							RetiredDate:  metav1.Time{Time: expiredTime},
							DeletionDate: &metav1.Time{Time: expiredTime.Add(30 * time.Minute)},
						},
						{
							ID:           "valid-key",
							Name:         "valid-name",
							CreatedDate:  metav1.Time{Time: validTime},
							RetiredDate:  metav1.Time{Time: time.Now()},
							DeletionDate: &metav1.Time{Time: time.Now().Add(30 * time.Minute)},
						},
					},
				},
			},
			mockDeleter:         &MockInstanceDeleter{},
			wantNewKeysCount:    1,
			wantErr:             false,
			wantDeleteCallCount: 1,
		},
		{
			name: "DeleteExpiredKeysWithError",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "expired-key",
							Name:         "expired-name",
							CreatedDate:  metav1.Time{Time: expiredTime},
							RetiredDate:  metav1.Time{Time: expiredTime},
							DeletionDate: &metav1.Time{Time: expiredTime.Add(30 * time.Minute)},
						},
					},
				},
			},
			mockDeleter: &MockInstanceDeleter{
				err: errMockInstanceDelete,
			},
			wantNewKeysCount:    1, // Key should be kept if deletion fails
			wantErr:             true,
			wantDeleteCallCount: 1,
		},
		{
			name: "DeleteExpiredKeysWithTransientVerifyError",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "expired-key",
							Name:         "expired-name",
							CreatedDate:  metav1.Time{Time: expiredTime},
							RetiredDate:  metav1.Time{Time: expiredTime},
							DeletionDate: &metav1.Time{Time: expiredTime.Add(30 * time.Minute)},
						},
					},
				},
			},
			mockDeleter: &MockInstanceDeleter{
				err: fmt.Errorf("read-back failed: %w", ErrVerifyTransient),
			},
			wantNewKeysCount:    1, // Key kept for retry
			wantErr:             true,
			wantDeleteCallCount: 1,
		},
		{
			name: "NoExpiredKeys",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
						Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "valid-key",
							Name:         "valid-name",
							CreatedDate:  metav1.Time{Time: validTime},
							RetiredDate:  metav1.Time{Time: time.Now()},
							DeletionDate: &metav1.Time{Time: time.Now().Add(30 * time.Minute)},
						},
					},
				},
			},
			mockDeleter:         &MockInstanceDeleter{},
			wantNewKeysCount:    1,
			wantErr:             false,
			wantDeleteCallCount: 0,
		},
		{
			name: "NoTTL_DeletesOnlyBeyondRetention",
			cr: &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{
					Rotation: &v1alpha1.RotationParameters{
						Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
					},
				},
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:          "beyond-retention-key",
							Name:        "beyond-retention-name",
							RetiredDate: metav1.Time{Time: now.Add(-49 * time.Hour)},
						},
						{
							ID:          "within-retention-key",
							Name:        "within-retention-name",
							RetiredDate: metav1.Time{Time: now.Add(-time.Hour)},
						},
					},
				},
			},
			mockDeleter:         &MockInstanceDeleter{},
			wantNewKeysCount:    1,
			wantErr:             false,
			wantDeleteCallCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewSBKeyRotator(tt.mockDeleter)
			mockDeleter := tt.mockDeleter.(*MockInstanceDeleter)

			gotKeys, err := r.DeleteExpiredKeys(context.Background(), tt.cr)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}

			assert.Equal(t, tt.wantNewKeysCount, len(gotKeys))
			assert.Equal(t, tt.wantDeleteCallCount, mockDeleter.deleteCallCount)

			// On a failed deletion the kept key must record the attempt and the
			// error so the leak is visible/alertable.
			if tt.name == "DeleteExpiredKeysWithError" {
				assert.Len(t, gotKeys, 1)
				assert.Equal(t, int32(1), gotKeys[0].DeletionAttempts)
				assert.NotEmpty(t, gotKeys[0].LastDeletionError)
			}

			// A transient verification failure is not a proven leak: the key is
			// kept for retry but must NOT record failure bookkeeping, otherwise
			// a binding that is already gone raises a spurious leak alert.
			if tt.name == "DeleteExpiredKeysWithTransientVerifyError" {
				assert.Len(t, gotKeys, 1)
				assert.Equal(t, int32(0), gotKeys[0].DeletionAttempts)
				assert.Empty(t, gotKeys[0].LastDeletionError)
			}

			// Only the key retired beyond the default retention is deleted;
			// the recently retired one must survive.
			if tt.name == "NoTTL_DeletesOnlyBeyondRetention" {
				assert.Len(t, gotKeys, 1)
				assert.Equal(t, "within-retention-key", gotKeys[0].ID)
			}
		})
	}
}

func TestSBKeyRotator_DeleteRetiredKeys(t *testing.T) {
	tests := []struct {
		name           string
		cr             *v1alpha1.ServiceBinding
		mockDeleter    BindingDeleter
		wantErr        bool
		wantAttempts   int32
		wantLastErrSet bool
	}{
		{
			name: "DeleteAllRetiredKeysSuccessfully",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "key1",
							Name:         "name1",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{Time: time.Now().Add(-time.Hour)},
							DeletionDate: nil,
						},
						{
							ID:           "key2",
							Name:         "name2",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{},
							DeletionDate: nil,
						},
					},
				},
			},
			mockDeleter: &MockInstanceDeleter{},
			wantErr:     false,
		},
		{
			name: "DeleteRetiredKeysWithError",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "key1",
							Name:         "name1",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{Time: time.Now().Add(-time.Hour)},
							DeletionDate: nil,
						},
						{
							ID:           "key2",
							Name:         "name2",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{Time: time.Now().Add(-time.Hour)},
							DeletionDate: nil,
						},
					},
				},
			},
			mockDeleter: &MockInstanceDeleter{
				err: errMockInstanceDelete,
			},
			wantErr: true,
			// A stuck key must not hide the others: every key is attempted and
			// each failure records the attempt/error so the leak is alertable.
			wantAttempts:   1,
			wantLastErrSet: true,
		},
		{
			name: "DeleteRetiredKeysWithTransientVerifyError",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{
						{
							ID:           "key1",
							Name:         "name1",
							CreatedDate:  metav1.Time{Time: time.Now().Add(-2 * time.Hour)},
							RetiredDate:  metav1.Time{Time: time.Now().Add(-time.Hour)},
							DeletionDate: nil,
						},
					},
				},
			},
			mockDeleter: &MockInstanceDeleter{
				err: fmt.Errorf("read-back failed: %w", ErrVerifyTransient),
			},
			wantErr: true,
			// A transient verification failure is not a proven leak: retry
			// without recording failure bookkeeping.
			wantAttempts:   0,
			wantLastErrSet: false,
		},
		{
			name: "NoRetiredKeys",
			cr: &v1alpha1.ServiceBinding{
				Status: v1alpha1.ServiceBindingStatus{
					RetiredKeys: []*v1alpha1.RetiredSBResource{},
				},
			},
			mockDeleter: &MockInstanceDeleter{},
			wantErr:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewSBKeyRotator(tt.mockDeleter)
			mockDeleter := tt.mockDeleter.(*MockInstanceDeleter)

			err := r.DeleteRetiredKeys(context.Background(), tt.cr)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), errDeleteRetiredKey)
			} else {
				assert.NoError(t, err)
			}

			expectedCallCount := len(tt.cr.Status.RetiredKeys)
			assert.Equal(t, expectedCallCount, mockDeleter.deleteCallCount)

			// Bookkeeping is consistent with DeleteExpiredKeys: a proven delete
			// failure records the attempt/error, a transient verify failure does not.
			for _, key := range tt.cr.Status.RetiredKeys {
				assert.Equal(t, tt.wantAttempts, key.DeletionAttempts)
				if tt.wantLastErrSet {
					assert.NotEmpty(t, key.LastDeletionError)
				} else {
					assert.Empty(t, key.LastDeletionError)
				}
			}
		})
	}
}

// Mock implementation for InstanceDeleter
var _ BindingDeleter = &MockInstanceDeleter{}

type MockInstanceDeleter struct {
	err             error
	deleteCallCount int
}

func (m *MockInstanceDeleter) DeleteBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) error {
	m.deleteCallCount++
	return m.err
}

func TestDeletionDate(t *testing.T) {
	baseTime := time.Date(2023, 1, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name         string
		baseTime     time.Time
		rotation     *v1alpha1.RotationParameters
		expectedTime time.Time
	}{
		{
			name:     "Normal case with TTL 24h and Frequency 6h",
			baseTime: baseTime,
			rotation: &v1alpha1.RotationParameters{
				TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
				Frequency: &providerv1alpha1.Duration{Duration: 6 * time.Hour},
			},
			expectedTime: baseTime.Add(18 * time.Hour), // TTL - Frequency = 24h - 6h = 18h
		},
		{
			name:     "Edge case with TTL equal to Frequency",
			baseTime: baseTime,
			rotation: &v1alpha1.RotationParameters{
				TTL:       &providerv1alpha1.Duration{Duration: 6 * time.Hour},
				Frequency: &providerv1alpha1.Duration{Duration: 6 * time.Hour},
			},
			expectedTime: baseTime, // TTL - Frequency = 6h - 6h = 0h
		},
		{
			name:     "Large TTL with small Frequency",
			baseTime: baseTime,
			rotation: &v1alpha1.RotationParameters{
				TTL:       &providerv1alpha1.Duration{Duration: 7 * 24 * time.Hour}, // 7 days
				Frequency: &providerv1alpha1.Duration{Duration: 1 * time.Hour},
			},
			expectedTime: baseTime.Add(7*24*time.Hour - time.Hour), // 7 days - 1 hour
		},
		{
			name:         "No TTL: retired binding kept for the default retention",
			baseTime:     baseTime,
			rotation:     &v1alpha1.RotationParameters{Frequency: &providerv1alpha1.Duration{Duration: time.Hour}},
			expectedTime: baseTime.Add(48 * time.Hour),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := deletionDate(tt.baseTime, tt.rotation)
			assert.Equal(t, tt.expectedTime, result.Time)
		})
	}
}

func TestSBKeyRotator_ValidateRotationSettings(t *testing.T) {
	tests := []struct {
		name            string
		rotation        *v1alpha1.RotationParameters
		wantReason      string
		wantMsgContains []string
	}{
		{
			name:            "NoTTL_ShortFrequency",
			rotation:        &v1alpha1.RotationParameters{Frequency: &providerv1alpha1.Duration{Duration: time.Hour}},
			wantReason:      "EnabledWithWarning",
			wantMsgContains: []string{"48h0m0s", "setting a TTL"},
		},
		{
			name:       "NoTTL_LongFrequency",
			rotation:   &v1alpha1.RotationParameters{Frequency: &providerv1alpha1.Duration{Duration: 48 * time.Hour}},
			wantReason: "Enabled",
		},
		{
			name: "TTL_Normal",
			rotation: &v1alpha1.RotationParameters{
				Frequency: &providerv1alpha1.Duration{Duration: 6 * time.Hour},
				TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			},
			wantReason:      "EnabledWithWarning",
			wantMsgContains: []string{"TTL=24h0m0s", "reducing TTL"},
		},
		{
			name: "TTL_Close",
			rotation: &v1alpha1.RotationParameters{
				Frequency: &providerv1alpha1.Duration{Duration: 12 * time.Hour},
				TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			},
			wantReason: "Enabled",
		},
		{
			name:       "Disabled",
			rotation:   nil,
			wantReason: "Disabled",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{Rotation: tt.rotation},
			}

			NewSBKeyRotator(nil).ValidateRotationSettings(cr)

			cond := cr.Status.GetCondition(TypeRotationStatus)
			assert.Equal(t, tt.wantReason, string(cond.Reason))
			for _, want := range tt.wantMsgContains {
				assert.Contains(t, cond.Message, want)
			}
		})
	}
}
