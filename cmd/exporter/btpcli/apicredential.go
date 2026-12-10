package btpcli

import (
	"context"
)

// The 'btp list security/api-credential' command returns a top-level JSON array,
// so we unmarshal directly into the slice. The list carries metadata only. Do
// not add secret-bearing fields to ApiCredential.

func (c *BtpCli) ListSubaccountApiCredentials(ctx context.Context, subaccountID string) ([]ApiCredential, error) {
	var credentials []ApiCredential

	err := c.ExecuteJSON(ctx, &credentials, "list", "security/api-credential", "--subaccount", subaccountID)
	if err != nil {
		return nil, err
	}

	return credentials, nil
}

// Note the mixed-case json tags matching the CLI output. SubaccountID is set
// from the query context, not the response.
type ApiCredential struct {
	SubaccountID   string `json:"-"`
	Name           string `json:"name,omitempty"`
	ReadOnly       bool   `json:"read-only,omitempty"`
	CredentialType string `json:"credential-type,omitempty"`
}
