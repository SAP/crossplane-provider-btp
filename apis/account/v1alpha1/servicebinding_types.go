package v1alpha1

import (
	"reflect"

	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	providerv1alpha1 "github.com/sap/crossplane-provider-btp/apis/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type ServiceBindingOperationType string

type ServiceBindingOperationState string

const (
	ServiceBindingLastOperationTypeCreate ServiceBindingOperationType = "create"
	ServiceBindingLastOperationTypeDelete ServiceBindingOperationType = "delete"

	ServiceBindingLastOperationStatePending   ServiceBindingOperationState = "pending"
	ServiceBindingLastOperationStateSucceeded ServiceBindingOperationState = "succeeded"
)

// ServiceBindingParameters are the configurable fields of a ServiceBinding.
type ServiceBindingParameters struct {
	// Name of the service instance in btp, required
	Name string `json:"name"`

	// Parameters in JSON or YAML format, will be merged with yaml parameters and secret parameters, will overwrite duplicated keys from secrets
	// +kubebuilder:validation:Optional
	Parameters runtime.RawExtension `json:"parameters,omitempty"`

	// Parameters stored in secret, will be merged with spec parameters
	// +kubebuilder:validation:Optional
	ParameterSecretRefs []xpv1.SecretKeySelector `json:"parameterSecretRefs,omitempty"`

	// (String) The ID of the subaccount.
	// The ID of the subaccount.
	// +crossplane:generate:reference:type=github.com/sap/crossplane-provider-btp/apis/account/v1alpha1.Subaccount
	// +crossplane:generate:reference:extractor=github.com/sap/crossplane-provider-btp/apis/account/v1alpha1.SubaccountUuid()
	// +crossplane:generate:reference:refFieldName=SubaccountRef
	// +crossplane:generate:reference:selectorFieldName=SubaccountSelector
	SubaccountID *string `json:"subaccountId,omitempty" tf:"subaccount_id,omitempty"`

	// Reference to a Subaccount in account to populate subaccountId.
	// +kubebuilder:validation:Optional
	SubaccountRef *xpv1.Reference `json:"subaccountRef,omitempty" tf:"-" reference-group:"account.btp.sap.crossplane.io" reference-kind:"Subaccount" reference-apiversion:"v1alpha1"`

	// Selector for a Subaccount in account to populate subaccountId.
	// +kubebuilder:validation:Optional
	SubaccountSelector *xpv1.Selector `json:"subaccountSelector,omitempty" tf:"-"`

	// (String) The ID of the service instance associated with the binding.
	// The ID of the service instance associated with the binding.
	// +crossplane:generate:reference:type=github.com/sap/crossplane-provider-btp/apis/account/v1alpha1.ServiceInstance
	// +crossplane:generate:reference:extractor=github.com/sap/crossplane-provider-btp/apis/account/v1alpha1.ServiceInstanceUuid()
	// +crossplane:generate:reference:refFieldName=ServiceInstanceRef
	// +crossplane:generate:reference:selectorFieldName=ServiceInstanceSelector
	// +kubebuilder:validation:Optional
	ServiceInstanceID *string `json:"serviceInstanceId,omitempty" tf:"service_instance_id,omitempty"`

	// Reference to a ServiceInstance in account to populate serviceInstanceId.
	// +kubebuilder:validation:Optional
	ServiceInstanceRef *xpv1.Reference `json:"serviceInstanceRef,omitempty" tf:"-" reference-group:"account.btp.sap.crossplane.io" reference-kind:"ServiceInstance" reference-apiversion:"v1alpha1"`

	// Selector for a ServiceInstance in account to populate serviceInstanceId.
	// +kubebuilder:validation:Optional
	ServiceInstanceSelector *xpv1.Selector `json:"serviceInstanceSelector,omitempty" tf:"-"`
}

// +kubebuilder:validation:XValidation:rule="!has(self.ttl) || (has(self.frequency) && duration(self.ttl) >= duration(self.frequency))",message="ttl must be greater than or equal to frequency"
type RotationParameters struct {
	// Frequency defines how often the active key should be rotated.
	// +kubebuilder:validation:Required
	Frequency *providerv1alpha1.Duration `json:"frequency"`

	// TTL (Time-To-Live) defines the total time a credential is valid for before it is deleted.
	// Must be >= frequency. If unset, a retired credential is deleted 48h after it was retired.
	// +kubebuilder:validation:Optional
	TTL *providerv1alpha1.Duration `json:"ttl,omitempty"`
}

// ServiceBindingObservation are the observable fields of a ServiceBinding.
type ServiceBindingObservation struct {
	// The ID of the service binding resource
	ID string `json:"id,omitempty"`

	// The name of the service binding resource
	Name string `json:"name,omitempty"`

	// Additional TF resource fields from SubaccountServiceBinding for the current active binding
	// The date and time when the resource was created
	CreatedDate *metav1.Time `json:"createdDate,omitempty"`

	// The date and time when the resource was last modified
	LastModified *metav1.Time `json:"lastModified,omitempty"`

	// Shows whether the service binding is ready
	Ready *bool `json:"ready,omitempty"`

	// The current state of the service binding (in progress, failed, succeeded)
	State *string `json:"state,omitempty"`

	// The parameters of the service binding as a valid JSON object
	Parameters *string `json:"parameters,omitempty"`
}

// RetiredSBResource contains only the essential tracking information for retired service binding instances
// +kubebuilder:object:generate=true
type RetiredSBResource struct {
	// The ID of the service binding resource
	ID string `json:"id,omitempty"`

	// The name of the service binding resource
	Name string `json:"name,omitempty"`

	// The date and time when the resource was created
	CreatedDate metav1.Time `json:"createdDate"`

	// The date and time when the replacement binding became active
	RetiredDate metav1.Time `json:"retiredDate"`

	// The date and time when the resource will be deleted.
	// May change if the rotation settings change
	DeletionDate *metav1.Time `json:"deletionDate"`

	// DeletionAttempts counts how many times deletion of this retired binding
	// has been attempted and did not verifiably remove it from Service Manager.
	// It stays at 0 while deletion is not yet due; a non-zero value means the
	// binding is overdue and repeatedly failing to delete, so it is safe to
	// alert on.
	// +kubebuilder:validation:Optional
	DeletionAttempts int32 `json:"deletionAttempts,omitempty"`

	// LastDeletionError records the error from the most recent failed deletion
	// attempt, for operator visibility. Empty when the last attempt succeeded
	// or none has been made yet.
	// +kubebuilder:validation:Optional
	LastDeletionError string `json:"lastDeletionError,omitempty"`

	// RevocationRequestedAt is set when a force-revocation request covers this
	// binding. A marked binding is deleted on the next update regardless of
	// deletionDate.
	// +kubebuilder:validation:Optional
	RevocationRequestedAt *metav1.Time `json:"revocationRequestedAt,omitempty"`
}

// A ServiceBindingSpec defines the desired state of a ServiceBinding.
type ServiceBindingSpec struct {
	xpv1.ClusterManagedResourceSpec `json:",inline"`

	ForProvider ServiceBindingParameters `json:"forProvider"`

	// Rotation defines the parameters for rotating the service credential binding.
	// +kubebuilder:validation:Optional
	Rotation *RotationParameters `json:"rotation,omitempty"`

	// SecretFormat controls the format of the connection secret.
	// When set to "sap-kubernetes", the secret follows the SAP Kubernetes Service Binding specification
	// with metadata properties (type, label, plan, tags, instance_name, instance_guid) and a .metadata descriptor.
	// When omitted or empty, only the raw credentials are stored (default, backward-compatible).
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Enum="";"sap-kubernetes"
	SecretFormat string `json:"secretFormat,omitempty"`

	// SecretKey controls how credentials are stored in the connection secret.
	// When set, all credential properties are bundled into a single JSON key with this name
	// instead of being flattened into individual top-level keys.
	// Combined with secretFormat "sap-kubernetes", the .metadata descriptor marks this key
	// with "container: true" per the SAP Kubernetes Service Binding specification.
	// +kubebuilder:validation:Optional
	SecretKey *string `json:"secretKey,omitempty"`
}

// A ServiceBindingStatus represents the observed state of a ServiceBinding.
type ServiceBindingStatus struct {
	xpv1.ManagedResourceStatus `json:",inline"`
	AtProvider                 ServiceBindingObservation `json:"atProvider,omitempty"`

	// If the binding is rotated, `retiredBindings` stores resources that have been rotated out but are still transitionally retained due to `rotation.ttl` setting
	// +kubebuilder:validation:Optional
	RetiredKeys []*RetiredSBResource `json:"retiredKeys,omitempty"`
}

// +kubebuilder:object:root=true

// A ServiceBinding allows to manage a binding to a service instance in BTP
//
// External-Name Configuration:
//   - Follows Standard: yes
//   - Format: ServiceBinding GUID (UUID format)
//   - Note: spec.forProvider.serviceInstanceID (or its ref/selector) must be set for adoption to work
//   - How to find:
//   - UI: the cockpit shows only the binding name, not its GUID; use the CLI
//   - CLI: btp list services/binding --subaccount `<subaccount-guid>` (field: id)
//
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="EXTERNAL-NAME",type="string",JSONPath=".metadata.annotations.crossplane\\.io/external-name"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories={crossplane,managed,btp}
type ServiceBinding struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ServiceBindingSpec   `json:"spec"`
	Status ServiceBindingStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ServiceBindingList contains a list of ServiceBinding
type ServiceBindingList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ServiceBinding `json:"items"`
}

// ServiceBinding type metadata.
var (
	ServiceBindingKind             = reflect.TypeOf(ServiceBinding{}).Name()
	ServiceBindingGroupKind        = schema.GroupKind{Group: CRDGroup, Kind: ServiceBindingKind}.String()
	ServiceBindingKindAPIVersion   = ServiceBindingKind + "." + CRDGroupVersion.String()
	ServiceBindingGroupVersionKind = CRDGroupVersion.WithKind(ServiceBindingKind)
)

func init() {
	SchemeBuilder.Register(&ServiceBinding{}, &ServiceBindingList{})
}
