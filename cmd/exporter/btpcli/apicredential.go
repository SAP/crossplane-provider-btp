package btpcli

import "context"

// ListSubaccountApiCredentials retrieves the API credentials of a subaccount.
// The 'btp list security/api-credential' command returns a top-level JSON array.
// Its output contains secret material, so it is executed in sensitive mode and
// the raw output never surfaces in returned errors.
func (c *BtpCli) ListSubaccountApiCredentials(ctx context.Context, subaccountID string) ([]ApiCredential, error) {
	var response []ApiCredential
	if err := c.ExecuteSensitiveJSON(ctx, &response, "list security/api-credential", subaccountID,
		"list", "security/api-credential", "--subaccount", subaccountID); err != nil {
		return nil, err
	}
	return response, nil
}

// ApiCredential models only the non-secret metadata returned by
// 'btp list security/api-credential'. Secret material (client secret, private
// key, certificate) as well as client ID and endpoint URLs are deliberately not
// modelled, so they are dropped during unmarshalling and can never be exported.
// ReadOnly is a pointer so that a missing or null value can be distinguished
// from an explicit false and is not silently exported as read-write access.
type ApiCredential struct {
	Name           string `json:"name,omitempty"`
	ReadOnly       *bool  `json:"read-only,omitempty"`
	CredentialType string `json:"credential-type,omitempty"`
}
