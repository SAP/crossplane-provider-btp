package servicebindingclient

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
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
			// The active binding is identified by the external-name.
			meta.SetExternalName(tt.cr, tt.cr.Status.AtProvider.ID)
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

	rotation := func() *v1alpha1.RotationParameters {
		return &v1alpha1.RotationParameters{
			TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
		}
	}
	both := map[string]string{ForceRotationKey: "true", ForceRevocationKey: "true"}

	t.Run("RetiresExternalNameNotStaleID", func(t *testing.T) {
		cr := sbForRetirement(testBindingB1, map[string]string{ForceRotationKey: "true"}, rotation(), nil, &v1alpha1.RetiredSBResource{ID: testBindingB0})
		cr.Status.AtProvider.ID = testBindingB0
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 2) {
			assert.Equal(t, testBindingB1, cr.Status.RetiredKeys[1].ID)
		}
	})
	t.Run("Combined_MarksAllIncludingNew", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, both, rotation(), nil, &v1alpha1.RetiredSBResource{ID: testBindingB9})
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 2) {
			assert.Equal(t, testBindingB0, cr.Status.RetiredKeys[1].ID)
		}
		for _, key := range cr.Status.RetiredKeys {
			assert.NotNil(t, key.RevocationRequestedAt, key.ID)
		}
	})
	t.Run("D3_DeletionDateNow", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, both, nil, nil)
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 1) && assert.NotNil(t, cr.Status.RetiredKeys[0].DeletionDate) {
			assert.WithinDuration(t, time.Now(), cr.Status.RetiredKeys[0].DeletionDate.Time, time.Second)
		}
	})
	t.Run("Scheduled_DoesNotMark", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, nil, rotation(), &metav1.Time{Time: pastTime})
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 1) {
			assert.Nil(t, cr.Status.RetiredKeys[0].RevocationRequestedAt)
		}
	})
	t.Run("Pending_ReappliedAnnotationsMark", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, both, nil, nil, &v1alpha1.RetiredSBResource{ID: testBindingB0})
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 1) {
			assert.NotNil(t, cr.Status.RetiredKeys[0].RevocationRequestedAt)
		}
	})
	t.Run("Pending_CombinedNoUpdatePolicy_DoesNotMark", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, both, nil, nil, &v1alpha1.RetiredSBResource{ID: testBindingB0})
		cr.SetManagementPolicies(xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionCreate})
		assert.True(t, NewSBKeyRotator(nil).RetireBinding(cr))
		if assert.Len(t, cr.Status.RetiredKeys, 1) {
			assert.Nil(t, cr.Status.RetiredKeys[0].RevocationRequestedAt)
		}
	})
	t.Run("ForceRotationFalse_Revocation_WithRotation", func(t *testing.T) {
		cr := sbForRetirement(testBindingB0, map[string]string{ForceRotationKey: "false", ForceRevocationKey: "true"}, rotation(), &metav1.Time{Time: now})
		assert.False(t, NewSBKeyRotator(nil).RetireBinding(cr))
		assert.Empty(t, cr.Status.RetiredKeys)
	})
}

func sbForRetirement(externalName string, annotations map[string]string, rotation *v1alpha1.RotationParameters, createdDate *metav1.Time, keys ...*v1alpha1.RetiredSBResource) *v1alpha1.ServiceBinding {
	cr := sbWithKeys(externalName, keys...)
	meta.AddAnnotations(cr, annotations)
	cr.Spec.Rotation = rotation
	cr.Status.AtProvider.ID = externalName
	cr.Status.AtProvider.CreatedDate = createdDate
	return cr
}

func TestSBKeyRotator_NeedRetirement(t *testing.T) {
	pastTime := &metav1.Time{Time: time.Now().Add(-2 * time.Hour)}
	rotation := &v1alpha1.RotationParameters{
		TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
		Frequency: &providerv1alpha1.Duration{Duration: time.Hour},
	}
	both := map[string]string{ForceRotationKey: "true", ForceRevocationKey: "true"}
	revocation := map[string]string{ForceRevocationKey: "true"}

	tests := []struct {
		name        string
		annotations map[string]string
		rotation    *v1alpha1.RotationParameters
		createdDate *metav1.Time
		policies    xpv1.ManagementPolicies
		keys        []*v1alpha1.RetiredSBResource
		want        bool
	}{
		{name: "Pending_NoAnnotations_NoRotation", keys: []*v1alpha1.RetiredSBResource{{ID: testBindingB0}}, want: true},
		{name: "D3_BothAnnotations_NoRotation", annotations: both, want: true},
		{name: "D3_ForceRotationOnly_NoRotation", annotations: map[string]string{ForceRotationKey: "true"}, want: false},
		{name: "D3_ForceRotationFalse_Revocation", annotations: map[string]string{ForceRotationKey: "false", ForceRevocationKey: "true"}, want: false},
		{name: "D3_RevocationFalse", annotations: map[string]string{ForceRotationKey: "true", ForceRevocationKey: "false"}, want: false},
		{name: "Combined_PoliciesWithoutCreate", annotations: both, rotation: rotation, policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionUpdate}, want: false},
		{name: "Combined_PoliciesWithoutUpdate", annotations: both, rotation: rotation, policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionCreate}, want: false},
		{name: "ScheduledDue_Combined_NoUpdatePolicy", annotations: both, rotation: rotation, createdDate: pastTime, policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionCreate}, want: false},
		{name: "ScheduledDue_RevocationAlone", annotations: revocation, rotation: rotation, createdDate: pastTime, want: false},
		{name: "ScheduledDue_RevocationAlone_NoUpdatePolicy", annotations: revocation, rotation: rotation, createdDate: pastTime, policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionCreate}, want: true},
		{name: "ScheduledDue_NoAnnotations", rotation: rotation, createdDate: pastTime, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := sbForRetirement(testBindingB0, tt.annotations, tt.rotation, tt.createdDate, tt.keys...)
			cr.SetManagementPolicies(tt.policies)
			assert.Equal(t, tt.want, NewSBKeyRotator(nil).NeedRetirement(cr))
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
		{
			name: "ExpiredExternalName_Ignored",
			cr: func() *v1alpha1.ServiceBinding {
				cr := sbWithKeys(testBindingB0, &v1alpha1.RetiredSBResource{
					ID:          testBindingB0,
					Name:        "active-name",
					RetiredDate: metav1.Time{Time: expiredTime},
				})
				cr.Spec.Rotation = &v1alpha1.RotationParameters{
					TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
					Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
				}
				return cr
			}(),
			want: false,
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

func TestSBKeyRotator_DeleteDueKeys(t *testing.T) {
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

			gotKeys, err := r.DeleteDueKeys(context.Background(), tt.cr)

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

	rotation := func() *v1alpha1.RotationParameters {
		return &v1alpha1.RotationParameters{
			TTL:       &providerv1alpha1.Duration{Duration: time.Hour},
			Frequency: &providerv1alpha1.Duration{Duration: 30 * time.Minute},
		}
	}
	marked := func(id string) *v1alpha1.RetiredSBResource {
		return &v1alpha1.RetiredSBResource{
			ID:                    id,
			Name:                  id + "-name",
			RetiredDate:           metav1.Time{Time: now},
			RevocationRequestedAt: internal.Ptr(metav1.Time{Time: now}),
		}
	}

	t.Run("MarkedNotExpired_Deleted", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, marked(testBindingB1))
		cr.Spec.Rotation = rotation()
		deleter := &MockInstanceDeleter{}

		gotKeys, err := NewSBKeyRotator(deleter).DeleteDueKeys(context.Background(), cr)

		assert.NoError(t, err)
		assert.Empty(t, gotKeys)
		assert.Equal(t, []string{testBindingB1}, deleter.deleted)
	})

	t.Run("ExpiredExternalName_Kept", func(t *testing.T) {
		active := marked(testBindingB0)
		active.RetiredDate = metav1.Time{Time: expiredTime}
		cr := sbWithKeys(testBindingB0, active)
		cr.Spec.Rotation = rotation()
		deleter := &MockInstanceDeleter{}

		gotKeys, err := NewSBKeyRotator(deleter).DeleteDueKeys(context.Background(), cr)

		assert.NoError(t, err)
		assert.Equal(t, []*v1alpha1.RetiredSBResource{active}, gotKeys)
		assert.Zero(t, deleter.deleteCallCount)
	})

	t.Run("PartialFailure_KeepsMarkAndBookkeeping", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, marked(testBindingB1), marked(testBindingB2))
		cr.Spec.Rotation = rotation()
		deleter := &MockInstanceDeleter{errByID: map[string]error{testBindingB2: errMockInstanceDelete}}

		gotKeys, err := NewSBKeyRotator(deleter).DeleteDueKeys(context.Background(), cr)

		assert.ErrorIs(t, err, errMockInstanceDelete)
		assert.Equal(t, []string{testBindingB1, testBindingB2}, deleter.deleted)
		if assert.Len(t, gotKeys, 1) {
			assert.Equal(t, testBindingB2, gotKeys[0].ID)
			assert.Equal(t, int32(1), gotKeys[0].DeletionAttempts)
			assert.NotEmpty(t, gotKeys[0].LastDeletionError)
			assert.NotNil(t, gotKeys[0].RevocationRequestedAt)
		}
	})

	t.Run("VerifyTransient_NoBookkeeping", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, marked(testBindingB1))
		cr.Spec.Rotation = rotation()
		deleter := &MockInstanceDeleter{errByID: map[string]error{
			testBindingB1: fmt.Errorf("read-back failed: %w", ErrVerifyTransient),
		}}

		gotKeys, err := NewSBKeyRotator(deleter).DeleteDueKeys(context.Background(), cr)

		assert.ErrorIs(t, err, ErrVerifyTransient)
		if assert.Len(t, gotKeys, 1) {
			assert.Equal(t, testBindingB1, gotKeys[0].ID)
			assert.Zero(t, gotKeys[0].DeletionAttempts)
			assert.Empty(t, gotKeys[0].LastDeletionError)
			assert.NotNil(t, gotKeys[0].RevocationRequestedAt)
		}
	})
}

func TestSBKeyRotator_AcceptRevocation(t *testing.T) {
	earlier := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	cr := sbWithKeys(testBindingB0,
		&v1alpha1.RetiredSBResource{ID: testBindingB9},
		&v1alpha1.RetiredSBResource{ID: testBindingB1, RevocationRequestedAt: internal.Ptr(earlier)},
		&v1alpha1.RetiredSBResource{ID: testBindingB2},
	)

	got := NewSBKeyRotator(nil).AcceptRevocation(cr)

	assert.Equal(t, 2, got)
	assert.NotNil(t, cr.Status.RetiredKeys[0].RevocationRequestedAt)
	assert.Equal(t, earlier, *cr.Status.RetiredKeys[1].RevocationRequestedAt)
	assert.NotNil(t, cr.Status.RetiredKeys[2].RevocationRequestedAt)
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

			// Bookkeeping is consistent with DeleteDueKeys: a proven delete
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

	t.Run("SkipsExternalNameKey", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0,
			&v1alpha1.RetiredSBResource{ID: testBindingB9},
			&v1alpha1.RetiredSBResource{ID: testBindingB0},
		)
		deleter := &MockInstanceDeleter{}

		err := NewSBKeyRotator(deleter).DeleteRetiredKeys(context.Background(), cr)

		assert.NoError(t, err)
		assert.Equal(t, []string{testBindingB9}, deleter.deleted)
	})

	t.Run("OlderFailure_ReturnsError", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0,
			&v1alpha1.RetiredSBResource{ID: testBindingB9},
			&v1alpha1.RetiredSBResource{ID: testBindingB0},
		)
		deleter := &MockInstanceDeleter{errByID: map[string]error{testBindingB9: errMockInstanceDelete}}

		err := NewSBKeyRotator(deleter).DeleteRetiredKeys(context.Background(), cr)

		assert.ErrorIs(t, err, errMockInstanceDelete)
		assert.Equal(t, []string{testBindingB9}, deleter.deleted)
	})
}

// Mock implementation for InstanceDeleter
var _ BindingDeleter = &MockInstanceDeleter{}

// MockInstanceDeleter fails every deletion with err, or a binding with its
// errByID entry, and records the binding IDs it was called with in deleted.
type MockInstanceDeleter struct {
	err             error
	errByID         map[string]error
	deleteCallCount int
	deleted         []string
}

func (m *MockInstanceDeleter) DeleteBinding(ctx context.Context, cr *v1alpha1.ServiceBinding, targetName string, targetExternalName string) error {
	m.deleteCallCount++
	m.deleted = append(m.deleted, targetExternalName)
	if err, ok := m.errByID[targetExternalName]; ok {
		return err
	}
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
		{
			name:         "No rotation: retired binding is due immediately",
			baseTime:     baseTime,
			rotation:     nil,
			expectedTime: baseTime,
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
		name               string
		rotation           *v1alpha1.RotationParameters
		annotations        map[string]string
		keys               []*v1alpha1.RetiredSBResource
		wantReason         string
		wantMsgContains    []string
		wantMsgNotContains []string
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
		{
			name:            "NoRotation_ForceRotationOnly",
			annotations:     map[string]string{ForceRotationKey: "true"},
			wantReason:      "Disabled",
			wantMsgContains: []string{"ignored"},
		},
		{
			name:               "NoRotation_BothAnnotations",
			annotations:        map[string]string{ForceRotationKey: "true", ForceRevocationKey: "true"},
			wantReason:         "Disabled",
			wantMsgContains:    []string{"replaced", "deleted immediately"},
			wantMsgNotContains: []string{"ignored"},
		},
		{
			name: "MarksPending",
			rotation: &v1alpha1.RotationParameters{
				Frequency: &providerv1alpha1.Duration{Duration: 12 * time.Hour},
				TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			},
			keys: []*v1alpha1.RetiredSBResource{
				{ID: testBindingB9, RevocationRequestedAt: internal.Ptr(metav1.Now())},
				{ID: testBindingB1},
			},
			wantReason:      "Enabled",
			wantMsgContains: []string{"1 retired binding(s) pending revocation"},
		},
		{
			name: "WarningWithMarksPending",
			rotation: &v1alpha1.RotationParameters{
				Frequency: &providerv1alpha1.Duration{Duration: 6 * time.Hour},
				TTL:       &providerv1alpha1.Duration{Duration: 24 * time.Hour},
			},
			keys: []*v1alpha1.RetiredSBResource{
				{ID: testBindingB9, RevocationRequestedAt: internal.Ptr(metav1.Now())},
			},
			wantReason: "EnabledWithWarning",
			wantMsgContains: []string{
				"to avoid resource overhead. 1 retired binding(s) pending revocation",
			},
			wantMsgNotContains: []string{".."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &v1alpha1.ServiceBinding{
				Spec: v1alpha1.ServiceBindingSpec{Rotation: tt.rotation},
			}
			cr.SetAnnotations(tt.annotations)
			cr.Status.RetiredKeys = tt.keys

			NewSBKeyRotator(nil).ValidateRotationSettings(cr)

			cond := cr.Status.GetCondition(TypeRotationStatus)
			assert.Equal(t, tt.wantReason, string(cond.Reason))
			for _, want := range tt.wantMsgContains {
				assert.Contains(t, cond.Message, want)
			}
			for _, notWant := range tt.wantMsgNotContains {
				assert.NotContains(t, cond.Message, notWant)
			}
		})
	}
}

const (
	testBindingB0 = "00000000-0000-4000-8000-0000000000b0"
	testBindingB1 = "00000000-0000-4000-8000-0000000000b1"
	testBindingB2 = "00000000-0000-4000-8000-0000000000b2"
	testBindingB9 = "00000000-0000-4000-8000-0000000000b9"
)

func sbWithAnnotations(annotations map[string]string) *v1alpha1.ServiceBinding {
	cr := &v1alpha1.ServiceBinding{}
	cr.SetAnnotations(annotations)
	return cr
}

func sbWithKeys(externalName string, keys ...*v1alpha1.RetiredSBResource) *v1alpha1.ServiceBinding {
	cr := &v1alpha1.ServiceBinding{}
	meta.SetExternalName(cr, externalName)
	cr.Status.RetiredKeys = keys
	return cr
}

func TestRevocationRequested(t *testing.T) {
	tests := []struct {
		name  string
		value *string
		want  bool
	}{
		{name: "empty", value: internal.Ptr(""), want: true},
		{name: "true", value: internal.Ptr("true"), want: true},
		{name: "True", value: internal.Ptr("True"), want: true},
		{name: "TRUE", value: internal.Ptr("TRUE"), want: true},
		{name: "t", value: internal.Ptr("t"), want: true},
		{name: "1", value: internal.Ptr("1"), want: true},
		{name: "false", value: internal.Ptr("false"), want: false},
		{name: "FALSE", value: internal.Ptr("FALSE"), want: false},
		{name: "0", value: internal.Ptr("0"), want: false},
		{name: "f", value: internal.Ptr("f"), want: false},
		{name: "no", value: internal.Ptr("no"), want: false},
		{name: "off", value: internal.Ptr("off"), want: false},
		{name: "n", value: internal.Ptr("n"), want: false},
		{name: "yes", value: internal.Ptr("yes"), want: false},
		{name: "on", value: internal.Ptr("on"), want: false},
		{name: "garbage", value: internal.Ptr("garbage"), want: false},
		{name: "padded true", value: internal.Ptr(" true "), want: false},
		{name: "absent", value: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			annotations := map[string]string{}
			if tt.value != nil {
				annotations[ForceRevocationKey] = *tt.value
			}
			assert.Equal(t, tt.want, RevocationRequested(sbWithAnnotations(annotations)))
		})
	}
}

func TestForceRotationRequested(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		want        bool
	}{
		{name: "absent", annotations: map[string]string{}, want: false},
		{name: "false alone keeps presence semantics", annotations: map[string]string{ForceRotationKey: "false"}, want: true},
		{name: "no alone keeps presence semantics", annotations: map[string]string{ForceRotationKey: "no"}, want: true},
		{name: "false with false revocation", annotations: map[string]string{ForceRotationKey: "false", ForceRevocationKey: "false"}, want: true},
		{name: "false with no revocation", annotations: map[string]string{ForceRotationKey: "false", ForceRevocationKey: "no"}, want: true},
		{name: "empty with revocation", annotations: map[string]string{ForceRotationKey: "", ForceRevocationKey: "true"}, want: true},
		{name: "true with revocation", annotations: map[string]string{ForceRotationKey: "true", ForceRevocationKey: "true"}, want: true},
		{name: "True with revocation", annotations: map[string]string{ForceRotationKey: "True", ForceRevocationKey: "true"}, want: true},
		{name: "TRUE with revocation", annotations: map[string]string{ForceRotationKey: "TRUE", ForceRevocationKey: "true"}, want: true},
		{name: "t with revocation", annotations: map[string]string{ForceRotationKey: "t", ForceRevocationKey: "true"}, want: true},
		{name: "1 with revocation", annotations: map[string]string{ForceRotationKey: "1", ForceRevocationKey: "true"}, want: true},
		{name: "false with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "false", ForceRevocationKey: "true"}, want: false},
		{name: "0 with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "0", ForceRevocationKey: "true"}, want: false},
		{name: "no with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "no", ForceRevocationKey: "true"}, want: false},
		{name: "off with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "off", ForceRevocationKey: "true"}, want: false},
		{name: "n with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "n", ForceRevocationKey: "true"}, want: false},
		{name: "yes with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "yes", ForceRevocationKey: "true"}, want: false},
		{name: "on with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "on", ForceRevocationKey: "true"}, want: false},
		{name: "garbage with revocation counts as absent", annotations: map[string]string{ForceRotationKey: "garbage", ForceRevocationKey: "true"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ForceRotationRequested(sbWithAnnotations(tt.annotations)))
		})
	}
}

func TestRevocationAloneRequested(t *testing.T) {
	tests := []struct {
		name        string
		annotations map[string]string
		want        bool
	}{
		{name: "revocation alone", annotations: map[string]string{ForceRevocationKey: "true"}, want: true},
		{name: "combined request", annotations: map[string]string{ForceRotationKey: "true", ForceRevocationKey: "true"}, want: false},
		{name: "false rotation counts as absent", annotations: map[string]string{ForceRotationKey: "false", ForceRevocationKey: "true"}, want: true},
		{name: "yes rotation counts as absent", annotations: map[string]string{ForceRotationKey: "yes", ForceRevocationKey: "true"}, want: true},
		{name: "false revocation", annotations: map[string]string{ForceRevocationKey: "false"}, want: false},
		{name: "off revocation", annotations: map[string]string{ForceRevocationKey: "off"}, want: false},
		{name: "none", annotations: map[string]string{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, RevocationAloneRequested(sbWithAnnotations(tt.annotations)))
		})
	}
}

func TestRetirementPending(t *testing.T) {
	t.Run("external-name among retired keys", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, &v1alpha1.RetiredSBResource{ID: testBindingB9}, &v1alpha1.RetiredSBResource{ID: testBindingB0})
		assert.True(t, RetirementPending(cr))
	})
	t.Run("external-name not retired", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, &v1alpha1.RetiredSBResource{ID: testBindingB9})
		assert.False(t, RetirementPending(cr))
	})
	t.Run("stale atProvider.id does not count", func(t *testing.T) {
		cr := sbWithKeys(testBindingB1, &v1alpha1.RetiredSBResource{ID: testBindingB0})
		cr.Status.AtProvider.ID = testBindingB0
		assert.False(t, RetirementPending(cr))
	})
}

func TestRevocationPending(t *testing.T) {
	marked := &metav1.Time{Time: time.Now()}
	t.Run("marked retired key", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, &v1alpha1.RetiredSBResource{ID: testBindingB9, RevocationRequestedAt: marked})
		assert.True(t, RevocationPending(cr))
		assert.Equal(t, []string{testBindingB9}, MarkedKeyIDs(cr))
	})
	t.Run("only marked key is the external-name", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0,
			&v1alpha1.RetiredSBResource{ID: testBindingB9},
			&v1alpha1.RetiredSBResource{ID: testBindingB0, RevocationRequestedAt: marked})
		assert.False(t, RevocationPending(cr))
		assert.Equal(t, []string{testBindingB0}, MarkedKeyIDs(cr))
	})
	t.Run("no marks", func(t *testing.T) {
		cr := sbWithKeys(testBindingB0, &v1alpha1.RetiredSBResource{ID: testBindingB9})
		assert.False(t, RevocationPending(cr))
		assert.Empty(t, MarkedKeyIDs(cr))
	})
}

func TestPolicyAllows(t *testing.T) {
	tests := []struct {
		name     string
		policies xpv1.ManagementPolicies
		action   xpv1.ManagementAction
		want     bool
	}{
		{name: "nil", policies: nil, action: xpv1.ManagementActionUpdate, want: true},
		{name: "empty", policies: xpv1.ManagementPolicies{}, action: xpv1.ManagementActionUpdate, want: true},
		{name: "all", policies: xpv1.ManagementPolicies{xpv1.ManagementActionAll}, action: xpv1.ManagementActionUpdate, want: true},
		{name: "observe only", policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve}, action: xpv1.ManagementActionUpdate, want: false},
		{name: "observe update, create", policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionUpdate}, action: xpv1.ManagementActionCreate, want: false},
		{name: "observe update, update", policies: xpv1.ManagementPolicies{xpv1.ManagementActionObserve, xpv1.ManagementActionUpdate}, action: xpv1.ManagementActionUpdate, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cr := &v1alpha1.ServiceBinding{}
			cr.SetManagementPolicies(tt.policies)
			assert.Equal(t, tt.want, PolicyAllows(cr, tt.action))
		})
	}
}
