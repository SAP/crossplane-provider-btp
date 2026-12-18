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

const KindName = "subaccountapicredential"

var (
	credentialCache resources.ResourceCache[*apiCredential]
	credentialParam = configparam.StringSlice(KindName, "API credential ID (subaccountID/name) or regex matching the credential name.").
			WithFlagName(KindName).
			WithExample("--subaccountapicredential '.*'")
)

func init() {
	resources.RegisterKind(exporter{})
}

type exporter struct{}

var _ resources.Kind = exporter{}

func (e exporter) Param() configparam.ConfigParam { return credentialParam }

func (e exporter) KindName() string { return KindName }

func (e exporter) Export(ctx context.Context, client *btpcli.BtpCli, handler export.EventHandler, options resources.Options) error {
	cache, err := Get(ctx, client, options)
	if err != nil {
		return fmt.Errorf("failed to get subaccount API credentials: %w", err)
	}
	slog.DebugContext(ctx, "API credentials after selection", "count", cache.Len())
	if cache.Len() == 0 {
		handler.Warn(fmt.Errorf("no subaccount API credentials found"))
	}
	for _, credential := range cache.All() {
		handler.Resource(convertApiCredentialResource(ctx, client, credential, handler, options.ResolveReferences))
	}
	return nil
}

func Get(ctx context.Context, client *btpcli.BtpCli, options resources.Options) (resources.ResourceCache[*apiCredential], error) {
	if credentialCache != nil {
		return credentialCache, nil
	}
	subaccounts, err := subaccount.Get(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve subaccount cache: %w", err)
	}
	cache := resources.NewResourceCache[*apiCredential]()
	for _, subaccountID := range subaccounts.AllIDs() {
		credentials, err := client.ListSubaccountApiCredentials(ctx, subaccountID)
		if err != nil {
			return nil, fmt.Errorf("failed to list API credentials for subaccount %s: %w", subaccountID, err)
		}
		for _, credential := range credentials {
			cache.Set(&apiCredential{
				ApiCredential:       &credential,
				SubaccountID:        subaccountID,
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			})
		}
	}
	if err := resources.SelectCache(ctx, cache, credentialParam, options); err != nil {
		return nil, err
	}
	credentialCache = cache
	return credentialCache, nil
}

type apiCredential struct {
	*btpcli.ApiCredential
	*yaml.ResourceWithComment
	SubaccountID string
}

var _ resources.BtpResource = &apiCredential{}

func (c *apiCredential) GetID() string {
	return fmt.Sprintf("%s/%s", c.SubaccountID, c.Name)
}

func (c *apiCredential) GetDisplayName() string { return c.Name }

func (c *apiCredential) GetExternalName() string {
	if c.SubaccountID == "" || c.Name == "" {
		return resources.UndefinedExternalName
	}
	return c.GetID()
}

func (c *apiCredential) GenerateK8sResourceName() string {
	if c.GetExternalName() == resources.UndefinedExternalName {
		return resources.UndefinedName
	}
	name, err := resources.GenerateK8sResourceName(c.SubaccountID, c.Name)
	if err != nil {
		c.AddComment(fmt.Sprintf("cannot generate API credential resource name: %s", err))
	}
	return name
}
