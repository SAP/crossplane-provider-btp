package subaccountapicredential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"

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
	// credentialFailures holds the per-subaccount failures of the memoized discovery.
	credentialFailures []error
	credentialParam    = configparam.StringSlice(KindName, "API credential ID (subaccountID/name) or regex matching the credential name.").
				WithFlagName(KindName).
				WithExample("--subaccountapicredential '.*'")
)

func init() {
	resources.RegisterKind(exporter{})
}

// Reset clears the memoized API credential cache. Intended for tests.
func Reset() {
	credentialCache = nil
	credentialFailures = nil
}

type exporter struct{}

var _ resources.Kind = exporter{}

func (e exporter) Param() configparam.ConfigParam { return credentialParam }

func (e exporter) KindName() string { return KindName }

func (e exporter) Export(ctx context.Context, client *btpcli.BtpCli, handler export.EventHandler, options resources.Options) error {
	cache, failures, err := Get(ctx, client, options)
	if err != nil {
		return fmt.Errorf("failed to get subaccount API credentials: %w", err)
	}
	for _, failure := range failures {
		handler.Warn(failure)
	}
	slog.DebugContext(ctx, "API credentials after selection", "count", cache.Len())
	if cache.Len() == 0 {
		if len(failures) > 0 {
			handler.Warn(fmt.Errorf("no subaccount API credentials found; the result is incomplete because API credentials of %d subaccount(s) could not be listed", len(failures)))
		} else {
			handler.Warn(fmt.Errorf("no subaccount API credentials found"))
		}
	}
	names := make(map[string]string, cache.Len())
	for id, credential := range cache.All() {
		names[id] = credential.GenerateK8sResourceName()
	}
	resolved, renamed := resources.DisambiguateK8sResourceNames(names)

	for id, credential := range cache.All() {
		result := convertApiCredentialResource(ctx, client, credential, resolved[id], handler, options.ResolveReferences)
		if renamed[id] {
			result.AddComment(fmt.Sprintf(resources.WarnK8sResourceNameCollision, names[id]))
		}
		handler.Resource(result)
	}
	return nil
}

// Get lists the API credentials of every selected subaccount and applies the
// credential selection. A failure for a single subaccount does not abort the
// discovery: it is returned as a sanitized per-subaccount failure and the
// remaining subaccounts are still processed. An error is only returned when the
// discovery failed as a whole, so an empty cache without error and without
// failures means that no credential matched.
func Get(ctx context.Context, client *btpcli.BtpCli, options resources.Options) (resources.ResourceCache[*apiCredential], []error, error) {
	if credentialCache != nil {
		return credentialCache, credentialFailures, nil
	}
	subaccounts, err := subaccount.Get(ctx, client)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to retrieve subaccount cache: %w", err)
	}
	subaccountIDs := subaccounts.AllIDs()
	cache := resources.NewResourceCache[*apiCredential]()
	var failures []error
	for _, subaccountID := range subaccountIDs {
		credentials, err := client.ListSubaccountApiCredentials(ctx, subaccountID)
		if err != nil {
			failures = append(failures, fmt.Errorf("failed to list API credentials for subaccount %s, its API credentials are not exported: %s",
				subaccountID, sanitizeListError(ctx, err)))
			continue
		}
		for _, credential := range credentials {
			cache.Set(&apiCredential{
				ApiCredential:       &credential,
				SubaccountID:        subaccountID,
				ResourceWithComment: yaml.NewResourceWithComment(nil),
			})
		}
	}
	if len(subaccountIDs) > 0 && len(failures) == len(subaccountIDs) {
		return nil, nil, fmt.Errorf("failed to list API credentials for all %d subaccount(s): %w", len(subaccountIDs), errors.Join(failures...))
	}
	if err := resources.SelectCache(ctx, cache, credentialParam, options); err != nil {
		return nil, nil, err
	}
	credentialCache = cache
	credentialFailures = failures
	return credentialCache, credentialFailures, nil
}

// sanitizeListError describes a failed credential listing without the btp CLI
// output, which is embedded in the error and may contain credential material.
func sanitizeListError(ctx context.Context, err error) string {
	var (
		exitErr   *exec.ExitError
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
	)
	switch {
	case ctx.Err() != nil:
		return ctx.Err().Error()
	case errors.As(err, &exitErr):
		return fmt.Sprintf("btp CLI exited with code %d (output omitted)", exitErr.ExitCode())
	case errors.As(err, &syntaxErr), errors.As(err, &typeErr), errors.Is(err, btpcli.ErrUnexpectedResponse):
		return "unexpected btp CLI response format (output omitted)"
	default:
		return "btp CLI invocation failed (details omitted)"
	}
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
