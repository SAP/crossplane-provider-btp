package rolecollectionassignment

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/SAP/xp-clifford/cli/configparam"
	"github.com/SAP/xp-clifford/cli/export"
	"github.com/SAP/xp-clifford/yaml"

	"github.com/sap/crossplane-provider-btp/cmd/exporter/btpcli"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources"
	"github.com/sap/crossplane-provider-btp/cmd/exporter/resources/subaccount"
)

const KindName = "role-collection-assignment"

// externalNameSeparator and externalNameMaxLen must match the controller's
// internal/controller/security/rolecollectionassignment/external_name.go.
const (
	externalNameSeparator = "/"
	externalNameMaxLen    = 512
)

var (
	assignmentCache resources.ResourceCache[*roleCollectionAssignment]
	assignmentParam = configparam.StringSlice(KindName, "User name (or regex) of the role collection assignment to export.").
			WithFlagName(KindName).
			WithExample("--role-collection-assignment '.*'")
)

func init() {
	resources.RegisterKind(exporter{})
}

// Reset clears the memoized assignment cache. Intended for tests.
func Reset() {
	assignmentCache = nil
}

type exporter struct{}

var _ resources.Kind = exporter{}

func (e exporter) Param() configparam.ConfigParam { return assignmentParam }

func (e exporter) KindName() string { return KindName }

func (e exporter) Export(ctx context.Context, client *btpcli.BtpCli, handler export.EventHandler, options resources.Options) error {
	cache, err := Get(ctx, client, options)
	if err != nil {
		return fmt.Errorf("failed to get role collection assignments: %w", err)
	}
	slog.DebugContext(ctx, "Role collection assignments after selection", "count", cache.Len())
	if cache.Len() == 0 {
		handler.Warn(fmt.Errorf("no role collection assignments found"))
	}
	names := make(map[string]string, cache.Len())
	for id, assignment := range cache.All() {
		names[id] = assignment.GenerateK8sResourceName()
	}
	resolved, renamed := resources.DisambiguateK8sResourceNames(names)

	for id, assignment := range cache.All() {
		result := convertRoleCollectionAssignmentResource(assignment, resolved[id])
		if renamed[id] {
			result.AddComment(fmt.Sprintf(resources.WarnK8sResourceNameCollision, names[id]))
		}
		handler.Resource(result)
	}
	return nil
}

// Get collects the user assignments of every role collection in the selected
// subaccount(s). It reuses the subaccount selection made in subaccount.Get and
// lists role collections per subaccount, then reads each role collection's user
// assignments. Group assignments are intentionally not exported yet.
func Get(ctx context.Context, client *btpcli.BtpCli, options resources.Options) (resources.ResourceCache[*roleCollectionAssignment], error) {
	if assignmentCache != nil {
		return assignmentCache, nil
	}

	saCache, err := subaccount.Get(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("failed to retrieve subaccount cache: %w", err)
	}

	cache := resources.NewResourceCache[*roleCollectionAssignment]()
	for _, saID := range saCache.AllIDs() {
		roleCollections, err := client.ListRoleCollectionsForSubaccounts(ctx, saID)
		if err != nil {
			// A single subaccount lookup failure must not abort the whole export.
			slog.WarnContext(ctx, "Failed to list role collections for subaccount", "subaccount", saID, "error", err)
			continue
		}
		for _, rc := range roleCollections {
			users, err := client.ListRoleCollectionUserAssignments(ctx, saID, rc.Name)
			if err != nil {
				// A single role collection lookup failure must not abort the export.
				slog.WarnContext(ctx, "Failed to get user assignments for role collection",
					"subaccount", saID, "roleCollection", rc.Name, "error", err)
				continue
			}
			for _, user := range users {
				// The controller identifies the principal by XSUAA username and
				// origin. With a custom IdP the username may differ from the
				// e-mail, so the e-mail must not be used here.
				if user.Username == "" {
					continue
				}
				cache.Set(&roleCollectionAssignment{
					origin:              user.Origin,
					userName:            user.Username,
					roleCollectionName:  rc.Name,
					subaccountGUID:      saID,
					ResourceWithComment: yaml.NewResourceWithComment(nil),
				})
			}
		}
	}

	slog.DebugContext(ctx, "Total role collection assignments returned by BTP CLI", "count", cache.Len())

	if err := resources.SelectCache(ctx, cache, assignmentParam, options); err != nil {
		return nil, err
	}
	assignmentCache = cache
	return assignmentCache, nil
}

// roleCollectionAssignment wraps a single user-to-role-collection assignment.
// The assignment has no GUID of its own. Its external name is the compound
// 'origin/userName/roleCollectionName' (see the controller's BuildExternalName);
// its cache ID additionally carries the subaccount GUID.
type roleCollectionAssignment struct {
	origin             string
	userName           string
	roleCollectionName string
	// subaccountGUID disambiguates the cache ID and the generated k8s resource
	// name across subaccounts holding identically named assignments.
	subaccountGUID string

	*yaml.ResourceWithComment
}

var _ resources.BtpResource = &roleCollectionAssignment{}

// GetID returns 'subaccountGUID/origin/userName/roleCollectionName'. The
// external name alone is only unique within a subaccount (role collections such
// as "Subaccount Administrator" exist in every subaccount), so the subaccount
// GUID is prepended to keep cache entries from different subaccounts apart.
func (a *roleCollectionAssignment) GetID() string {
	return fmt.Sprintf("%s/%s", a.subaccountGUID, a.externalName())
}

func (a *roleCollectionAssignment) externalName() string {
	return strings.Join([]string{a.origin, a.userName, a.roleCollectionName}, externalNameSeparator)
}

// GetDisplayName returns the user name, which is what the selection widget shows
// and what the assignment selector matches against.
func (a *roleCollectionAssignment) GetDisplayName() string {
	return a.userName
}

// GetExternalName returns 'origin/userName/roleCollectionName'. The format must
// match the controller's BuildExternalName/ParseExternalName, so a value the
// controller would reject is reported as undefined (see hasInvalidSegment).
func (a *roleCollectionAssignment) GetExternalName() string {
	if a.hasMissingSegment() || a.hasInvalidSegment() {
		return resources.UndefinedExternalName
	}
	return a.externalName()
}

func (a *roleCollectionAssignment) hasMissingSegment() bool {
	return a.origin == "" || a.userName == "" || a.roleCollectionName == ""
}

// hasInvalidSegment mirrors the rules of the controller's ParseExternalName: the
// external name must split into exactly three segments on '/', no segment may
// have leading/trailing whitespace, and the whole value is length-limited.
func (a *roleCollectionAssignment) hasInvalidSegment() bool {
	for _, s := range []string{a.origin, a.userName, a.roleCollectionName} {
		if strings.Contains(s, externalNameSeparator) || s != strings.TrimSpace(s) {
			return true
		}
	}
	return len(a.externalName()) > externalNameMaxLen
}

// GenerateK8sResourceName builds a DNS-safe resource name from the role
// collection, origin, user and subaccount. The origin is part of the name because
// the same user name may be assigned once per identity provider; the subaccount
// GUID keeps assignments unique across subaccounts. The name is undefined
// whenever a segment of the external name is missing, so both names are derived
// from the same inputs.
func (a *roleCollectionAssignment) GenerateK8sResourceName() string {
	if a.hasMissingSegment() {
		return resources.UndefinedName
	}
	candidate := a.roleCollectionName + "." + a.origin + "." + a.userName
	name, err := resources.GenerateK8sResourceName(a.subaccountGUID, candidate)
	if err != nil {
		a.AddComment(fmt.Sprintf("cannot generate role collection assignment resource name: %s", err))
	}
	return name
}
