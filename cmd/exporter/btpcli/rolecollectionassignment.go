package btpcli

import (
	"context"
	"strconv"
)

// ListRoleCollectionUserAssignments retrieves the user assignments of a single
// role collection in a subaccount via
// `get security/role-collection <name> --subaccount <id> --show-user-assignments true --page <n>`.
//
// The CLI returns at most 500 direct assignments per page, so every page up to
// the reported totalPages is fetched and the items are concatenated.
//
// It returns the raw user entries (username, email, origin); deduplication and filtering
// of empty entries is left to the caller. Group assignments are not requested
// here; see --show-group-assignments for a future extension.
func (c *BtpCli) ListRoleCollectionUserAssignments(ctx context.Context, subaccountID, roleCollectionName string) ([]RoleCollectionUser, error) {
	var users []RoleCollectionUser

	for page := 1; ; page++ {
		var response RoleCollectionAssignmentsResponse

		err := c.ExecuteJSON(ctx, &response,
			"get", "security/role-collection", roleCollectionName,
			"--subaccount", subaccountID,
			"--show-user-assignments", "true",
			"--page", strconv.Itoa(page),
		)
		if err != nil {
			return nil, err
		}

		users = append(users, response.Items...)

		// A missing or zero totalPages is treated as a single page.
		if page >= response.TotalPages {
			return users, nil
		}
	}
}
