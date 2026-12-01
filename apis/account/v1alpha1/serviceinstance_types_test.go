package v1alpha1

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

const (
	offeringNameImmutableRule    = "!has(oldSelf.offeringName) || size(oldSelf.offeringName) == 0 || (has(self.offeringName) && self.offeringName == oldSelf.offeringName)"
	offeringNameImmutableMessage = "offeringName can't be updated once set"
)

// TestServiceInstanceCRDOfferingNameImmutable guards #1133: BTP can't change the
// offering of an existing instance, so the CRD must reject an edit to offeringName.
func TestServiceInstanceCRDOfferingNameImmutable(t *testing.T) {
	f := filepath.Join("..", "..", "..", "package", "crds", "account.btp.sap.crossplane.io_serviceinstances.yaml")
	raw, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Name    string `json:"name"`
				Storage bool   `json:"storage"`
				Schema  struct {
					OpenAPIV3Schema struct {
						Properties struct {
							Spec struct {
								Properties struct {
									ForProvider struct {
										Validations []struct {
											Rule    string `json:"rule"`
											Message string `json:"message"`
										} `json:"x-kubernetes-validations"`
									} `json:"forProvider"`
								} `json:"properties"`
							} `json:"spec"`
						} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatalf("%s: %v", f, err)
	}
	found := false
	for _, v := range crd.Spec.Versions {
		if !v.Storage {
			continue
		}
		found = true
		rules := v.Schema.OpenAPIV3Schema.Properties.Spec.Properties.ForProvider.Validations
		for _, r := range rules {
			if r.Rule == offeringNameImmutableRule && r.Message == offeringNameImmutableMessage {
				return
			}
		}
		t.Errorf("%s: storage version %s has no immutability rule for spec.forProvider.offeringName; want x-kubernetes-validations entry rule %q message %q, got %d rule(s): %+v",
			filepath.Base(f), v.Name, offeringNameImmutableRule, offeringNameImmutableMessage, len(rules), rules)
	}
	if !found {
		t.Fatalf("%s: no version with storage: true", filepath.Base(f))
	}
}
