package subaccount

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpv1 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/sap/crossplane-provider-btp/apis/account/v1alpha1"
	"github.com/sap/crossplane-provider-btp/btp"
	"github.com/sap/crossplane-provider-btp/internal/metrics/asynccompletion"
	accountclient "github.com/sap/crossplane-provider-btp/internal/openapi_clients/btp-accounts-service-api-go/pkg"
	"github.com/sap/crossplane-provider-btp/internal/testutils"
	trackingtest "github.com/sap/crossplane-provider-btp/internal/tracking/test"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
)

type timedSubaccountAPI struct {
	MockSubaccountClient
	createDelay, getDelay time.Duration
	createCalls           int
	requestedGUID         string
}

func (m *timedSubaccountAPI) CreateSubaccount(ctx context.Context) accountclient.ApiCreateSubaccountRequest {
	r := m.MockSubaccountClient.CreateSubaccount(ctx)
	r.ApiService = m
	return r
}

func (m *timedSubaccountAPI) CreateSubaccountExecute(r accountclient.ApiCreateSubaccountRequest) (*accountclient.SubaccountResponseObject, *http.Response, error) {
	m.createCalls++
	time.Sleep(m.createDelay)
	return m.MockSubaccountClient.CreateSubaccountExecute(r)
}

func (m *timedSubaccountAPI) GetSubaccount(ctx context.Context, guid string) accountclient.ApiGetSubaccountRequest {
	m.requestedGUID = guid
	r := m.MockSubaccountClient.GetSubaccount(ctx, guid)
	r.ApiService = m
	return r
}

func (m *timedSubaccountAPI) GetSubaccountExecute(r accountclient.ApiGetSubaccountRequest) (*accountclient.SubaccountResponseObject, *http.Response, error) {
	time.Sleep(m.getDelay)
	return m.MockSubaccountClient.GetSubaccountExecute(r)
}

const completionUID types.UID = "fixture-subaccount-uid"

func TestSubaccountCreateCompletion(t *testing.T) {
	for _, tc := range []struct{ state, outcome string }{{"OK", "success"}, {"CREATION_FAILED", "error"}, {"CANCELED", "error"}} {
		t.Run(tc.state, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api, cr, c, reg := newCompletionFixture(t)
				api.createDelay = 7 * time.Second
				api.getDelay = 2 * time.Second
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "OK")
				creator := connectForCompletion(t, c, cr)
				if _, err := creator.Create(t.Context(), cr); err != nil {
					t.Fatal(err)
				}
				if meta.GetExternalName(cr) != SAMPLE_GUID || ptr.Deref(cr.Status.AtProvider.SubaccountGuid, "") != SAMPLE_GUID ||
					ptr.Deref(cr.Status.AtProvider.Status, "") != "API message" ||
					!cr.GetCondition(xpv1.TypeReady).Equal(xpv1.Creating()) {
					t.Fatalf("unexpected CR after accepted create: %v", cr)
				}
				checkCompletionSamples(t, reg, "", 0) // Even an OK create response must await a GET.

				time.Sleep(43 * time.Second)
				pollCR := cr.DeepCopy()
				poller := connectForCompletion(t, c, pollCR)
				if creator == poller {
					t.Fatal("expected a new external client on reconnect")
				}
				api.returnSubaccount = completionResponse(SAMPLE_GUID, tc.state)
				obs, err := poller.Observe(t.Context(), pollCR)
				if err != nil || !obs.ResourceExists || !obs.ResourceUpToDate ||
					ptr.Deref(pollCR.Status.AtProvider.Status, "") != tc.state ||
					ptr.Deref(pollCR.Status.AtProvider.StatusMessage, "") != "API message" ||
					ptr.Deref(pollCR.Status.AtProvider.SubaccountGuid, "") != SAMPLE_GUID ||
					meta.GetExternalName(pollCR) != SAMPLE_GUID || api.requestedGUID != SAMPLE_GUID {
					t.Fatalf("unexpected observation %v, err %v, CR %v, GET target %q", obs, err, pollCR, api.requestedGUID)
				}
				if tc.state == "OK" && !pollCR.GetCondition(xpv1.TypeReady).Equal(xpv1.Available()) {
					t.Fatalf("OK observation did not mark Subaccount available: %v", pollCR.Status.Conditions)
				}
				checkCompletionSamples(t, reg, tc.outcome, 45)
				time.Sleep(time.Minute)
				if _, err := poller.Observe(t.Context(), pollCR); err != nil {
					t.Fatal(err)
				}
				checkCompletionSamples(t, reg, tc.outcome, 45)
			})
		})
	}

	for _, tc := range []struct {
		name         string
		createErr    string
		httpStatus   int
		shortCircuit bool
		emptyGUID    bool
		missingUID   bool
	}{
		{name: "conflict", createErr: "Please set external-name annotation", httpStatus: http.StatusConflict},
		{name: "rejected", createErr: "create rejected", httpStatus: http.StatusInternalServerError},
		{name: "started-short-circuit", shortCircuit: true},
		{name: "empty-create-GUID", emptyGUID: true},
		{name: "missing-UID", missingUID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api, cr, c, reg := newCompletionFixture(t)
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "CREATING")
				if tc.emptyGUID {
					api.returnSubaccount.Guid = ""
				}
				if tc.missingUID {
					cr.UID = ""
				}
				if tc.shortCircuit {
					cr.Status.AtProvider.Status = ptr.To("STARTED")
				}
				if tc.createErr != "" {
					api.returnErr = errors.New("create rejected")
					api.httpStatusCode = tc.httpStatus
				}
				e := connectForCompletion(t, c, cr)
				_, err := e.Create(t.Context(), cr)
				if tc.createErr == "" && err != nil || tc.createErr != "" && (err == nil || !strings.Contains(err.Error(), tc.createErr)) {
					t.Fatalf("unexpected create error: %v (want %q)", err, tc.createErr)
				}
				if tc.shortCircuit && api.createCalls != 0 {
					t.Fatal("STARTED create should not call the SDK")
				}
				if (tc.createErr != "" || tc.shortCircuit || tc.emptyGUID) && meta.GetExternalName(cr) != "" {
					t.Fatalf("unexpected external-name %q", meta.GetExternalName(cr))
				}
				api.returnErr = nil
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "OK")
				meta.SetExternalName(cr, SAMPLE_GUID)
				time.Sleep(time.Minute)
				if _, err := e.Observe(t.Context(), cr); err != nil {
					t.Fatal(err)
				}
				checkCompletionSamples(t, reg, "", 0)
			})
		})
	}

	const otherGUID = "22340000-0000-0000-0000-000000000000"
	for _, tc := range []struct {
		name, state, pollErr               string
		requestGUID, responseGUID          string
		missingGUID, differentUID, nilBody bool
	}{
		{name: "creating", state: "CREATING"},
		{name: "unknown-state", state: "SUSPENDED"},
		{name: "transient-GET-error", pollErr: "500 internal server error"},
		{name: "not-found", pollErr: "404 not found"},
		{name: "nil-response", nilBody: true},
		{name: "wrong-requested-GUID", requestGUID: otherGUID},
		{name: "wrong-returned-GUID", responseGUID: otherGUID},
		{name: "empty-returned-GUID", missingGUID: true},
		{name: "different-UID", differentUID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				api, cr, c, reg := newCompletionFixture(t)
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "CREATING")
				e := connectForCompletion(t, c, cr)
				if _, err := e.Create(t.Context(), cr); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Second)
				pollCR := cr.DeepCopy()
				if tc.requestGUID != "" {
					meta.SetExternalName(pollCR, tc.requestGUID)
				}
				if tc.differentUID {
					pollCR.UID = "different-uid"
				}
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "OK")
				if tc.state != "" {
					api.returnSubaccount.State = tc.state
				}
				if tc.responseGUID != "" || tc.missingGUID {
					api.returnSubaccount.Guid = tc.responseGUID
				}
				if tc.nilBody {
					api.returnSubaccount = nil
				}
				if tc.pollErr != "" {
					api.getSubaccountErr = errors.New(tc.pollErr)
				}
				obs, err := e.Observe(t.Context(), pollCR)
				if tc.pollErr != "" && !strings.Contains(tc.pollErr, "404") {
					if !errors.Is(err, api.getSubaccountErr) {
						t.Fatalf("GET error = %v; want %v", err, api.getSubaccountErr)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if tc.nilBody || tc.pollErr != "" {
					if obs.ResourceExists || pollCR.Status.AtProvider.Status != nil || pollCR.Status.AtProvider.SubaccountGuid != nil {
						t.Fatalf("failed/empty GET should reset remote status and report no resource: %v, %v", obs, pollCR.Status.AtProvider)
					}
				}
				checkCompletionSamples(t, reg, "", 0)

				time.Sleep(25 * time.Second)
				api.getSubaccountErr = nil
				api.returnSubaccount = completionResponse(SAMPLE_GUID, "OK")
				if _, err := e.Observe(t.Context(), cr); err != nil {
					t.Fatal(err)
				}
				checkCompletionSamples(t, reg, "success", 45)
			})
		})
	}

	t.Run("import-and-restart", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			api, cr, c, reg := newCompletionFixture(t)
			imported := NewSubaccount(cr.Name, WithExternalName(SAMPLE_GUID), WithData(cr.Spec.ForProvider), WithProviderConfig(*cr.Spec.ProviderConfigReference))
			imported.UID = cr.UID
			api.returnSubaccount = completionResponse(SAMPLE_GUID, "OK")
			e := connectForCompletion(t, c, imported)
			if _, err := e.Observe(t.Context(), imported); err != nil {
				t.Fatal(err)
			}
			checkCompletionSamples(t, reg, "", 0)
			if _, err := e.Create(t.Context(), cr); err != nil {
				t.Fatal(err)
			}
			time.Sleep(45 * time.Second)
			freshReg := prometheus.NewRegistry()
			fresh, err := asynccompletion.NewRecorder(freshReg)
			if err != nil {
				t.Fatal(err)
			}
			restarted := *c
			restarted.asyncCompletion = fresh
			copyCR := cr.DeepCopy()
			if _, err := connectForCompletion(t, &restarted, copyCR).Observe(t.Context(), copyCR); err != nil {
				t.Fatal(err)
			}
			checkCompletionSamples(t, freshReg, "", 0)
			if _, err := e.Observe(t.Context(), cr); err != nil {
				t.Fatal(err)
			}
			checkCompletionSamples(t, reg, "success", 45)
		})
	})
}

func newCompletionFixture(t *testing.T) (*timedSubaccountAPI, *v1alpha1.Subaccount, *connector, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	r, err := asynccompletion.NewRecorder(reg)
	if err != nil {
		t.Fatal(err)
	}
	const configName, cisSecret, saSecret = "test-provider", "test-cis", "test-sa"
	kube := testutils.NewFakeKubeClientBuilder().AddResources(
		testutils.NewProviderConfig(configName, cisSecret, saSecret),
		testutils.NewSecret(cisSecret, map[string][]byte{"data": []byte("fake-cis")}),
		testutils.NewSecret(saSecret, map[string][]byte{"credentials": []byte("fake-sa")}),
	).Build()
	api := &timedSubaccountAPI{}
	c := &connector{
		kube: &kube, usage: trackingtest.NoOpLegacyTracker{}, resourcetracker: trackingtest.NoOpReferenceResolverTracker{},
		asyncCompletion: r,
		newServiceFn: func(_, _ []byte) (*btp.Client, error) {
			return &btp.Client{AccountsServiceClient: &accountclient.APIClient{SubaccountOperationsAPI: api}}, nil
		},
	}
	cr := NewSubaccount("test-subaccount", WithProviderConfig(xpv1.Reference{Name: configName}),
		WithData(v1alpha1.SubaccountParameters{DisplayName: "Test Subaccount", Subdomain: "test-subaccount", Region: "eu12"}))
	cr.UID = completionUID
	return api, cr, c, reg
}

func completionResponse(guid, state string) *accountclient.SubaccountResponseObject {
	return &accountclient.SubaccountResponseObject{
		Guid: guid, State: state, StateMessage: ptr.To("API message"),
		DisplayName: "Test Subaccount", Subdomain: "test-subaccount", Region: "eu12",
	}
}

func connectForCompletion(t *testing.T, c *connector, cr *v1alpha1.Subaccount) managed.ExternalClient {
	t.Helper()
	e, err := c.Connect(t.Context(), cr)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func checkCompletionSamples(t *testing.T, reg *prometheus.Registry, outcome string, seconds float64) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "provider_btp_async_operation_completion_duration_seconds" {
			continue
		}
		series := family.GetMetric()
		if outcome == "" {
			t.Errorf("want no completion samples; got %v", series)
			return
		}
		if len(series) != 1 {
			t.Fatalf("want one %s series; got %v", outcome, series)
		}
		m := series[0]
		labels := make(map[string]string)
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		if labels["outcome"] != outcome || m.GetHistogram().GetSampleCount() != 1 || m.GetHistogram().GetSampleSum() != seconds {
			t.Errorf("want one %s sample of %vs; got %v", outcome, seconds, m)
		}
		return
	}
	if outcome != "" {
		t.Errorf("want one %s series; completion family missing", outcome)
	}
}
