package btpcli

import "context"

// ListRoleCollectionUserAssignments retrieves the user assignments of a single
// role collection in a subaccount via
// `get security/role-collection <name> --subaccount <id> --show-user-assignments true`.
//
// It returns the raw user entries (email + origin); deduplication and filtering
// of empty entries is left to the caller. Group assignments are not requested
// here; see --show-group-assignments for a future extension.
func (c *BtpCli) ListRoleCollectionUserAssignments(ctx context.Context, subaccountID, roleCollectionName string) ([]RoleCollectionUser, error) {
	var response RoleCollectionAssignmentsResponse

	err := c.ExecuteJSON(ctx, &response,
		"get", "security/role-collection", roleCollectionName,
		"--subaccount", subaccountID,
		"--show-user-assignments", "true",
	)
	if err != nil {
		return nil, err
	}

	return response.Items, nil
}
