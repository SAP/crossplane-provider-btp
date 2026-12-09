package subaccountapicredential

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/SAP/xp-clifford/cli/configparam"
	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/yaml"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
)

const (
	KindName = "subaccount-api-credential"
)

func init() {
	resources.RegisterKind(exporter{})
}

var (
	apiCredentialCache resources.ResourceCache[*subaccountApiCredential]
	apiCredentialParam = configparam.StringSlice(KindName, "Subaccount API credential name (or name fragment) to export. If specified, it must be a valid regex expression.").
				WithFlagName(KindName)
)

type exporter struct{}

var _ resources.Kind = exporter{}

func (e exporter) KindName() string {
	return KindName
}

func (e exporter) Param() configparam.ConfigParam {
	return apiCredentialParam
}

func (e exporter) Export(ctx context.Context, btpClient *btpcli.BtpCli, eventHandler export.EventHandler, options resources.Options) error {
	cache, err := Get(ctx, btpClient, options)
	if err != nil {
		return fmt.Errorf("failed to get cache with subaccount API credentials: %w", err)
	}
	slog.DebugContext(ctx, "Subaccount API credentials in cache after user selection", "count", cache.Len())

	if cache.Len() == 0 {
		eventHandler.Warn(fmt.Errorf("no subaccount API credentials found"))
	}

	for _, c := range cache.All() {
		eventHandler.Resource(convertSubaccountApiCredentialResource(ctx, btpClient, c, eventHandler, options.ResolveReferences))
	}

	return nil
}

func Get(ctx context.Context, btpClient *btpcli.BtpCli, options resources.Options) (resources.ResourceCache[*subaccountApiCredential], error) {
	if apiCredentialCache != nil {
		return apiCredentialCache, nil
	}

	saCache, err := subaccount.Get(ctx, btpClient)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve subaccount cache: %w", err)
	}

	cache := resources.NewResourceCache[*subaccountApiCredential]()
	for _, saID := range saCache.AllIDs() {
		credentials, err := btpClient.ListSubaccountApiCredentials(ctx, saID)
		if err != nil {
			return nil, fmt.Errorf("failed to get API credentials for subaccount %s: %w", saID, err)
		}
		for _, c := range credentials {
			c.SubaccountID = saID
			cache.Set(&subaccountApiCredential{
				apiCredential:       &c,
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			})
		}
	}

	slog.DebugContext(ctx, "Total subaccount API credentials returned by BTP CLI", "count", cache.Len())

	if err := resources.SelectCache(ctx, cache, apiCredentialParam, options); err != nil {
		return nil, err
	}
	apiCredentialCache = cache
	return apiCredentialCache, nil
}

type subaccountApiCredential struct {
	apiCredential *btpcli.ApiCredential
	*yaml.ResourceWithComment
}

var _ resources.BtpResource = &subaccountApiCredential{}

// A credential name is only unique within its subaccount, so the ID is scoped
// by the subaccount GUID to stay unique across subaccounts.
func (c *subaccountApiCredential) GetID() string {
	return fmt.Sprintf("%s/%s", c.apiCredential.SubaccountID, c.apiCredential.Name)
}

func (c *subaccountApiCredential) GetDisplayName() string {
	return c.apiCredential.Name
}

// The external name is the compound key <subaccount-id>/<name> (see
// config/btp_subaccount_api_credential/config.go compoundExternalNameFromState).
func (c *subaccountApiCredential) GetExternalName() string {
	if c.apiCredential.SubaccountID == "" || c.apiCredential.Name == "" {
		return resources.UndefinedExternalName
	}
	return fmt.Sprintf("%s/%s", c.apiCredential.SubaccountID, c.apiCredential.Name)
}

// The subaccount GUID is required because a credential name is only unique
// within its subaccount.
func (c *subaccountApiCredential) GenerateK8sResourceName() string {
	if c.apiCredential.Name == "" || c.apiCredential.SubaccountID == "" {
		return resources.UndefinedName
	}

	resourceName, err := resources.GenerateK8sResourceName(c.apiCredential.SubaccountID, c.apiCredential.Name)
	if err != nil {
		c.AddComment(fmt.Sprintf("cannot generate subaccount API credential name: %s", err))
	}

	return resourceName
}
