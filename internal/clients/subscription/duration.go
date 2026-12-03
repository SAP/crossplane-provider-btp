package subscription

import (
	"net/http"
	"strings"
)

const (
	saasProvisioningService = "saas_provisioning"
	getEntitledApplication  = "get_entitled_application"
	createSubscription      = "create_subscription"
	deleteSubscription      = "delete_subscription"
)

func subscriptionDurationOperation(escapedPrefix string) func(*http.Request) string {
	applications := escapedPrefix + "/saas-manager/v1/applications/"
	return func(req *http.Request) string {
		remainder, ok := strings.CutPrefix(req.URL.EscapedPath(), applications)
		if !ok {
			return ""
		}

		// Split the escaped path so an encoded slash in the app name remains data.
		app, suffix, hasSuffix := strings.Cut(remainder, "/")
		if app == "" {
			return ""
		}
		switch {
		case req.Method == http.MethodGet && !hasSuffix:
			return getEntitledApplication
		case req.Method == http.MethodPost && suffix == "subscription":
			return createSubscription
		case req.Method == http.MethodDelete && suffix == "subscription":
			return deleteSubscription
		}
		return ""
	}
}
